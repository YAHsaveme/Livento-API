package usecase

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

func (u *tiktokUsecase) InitDirectVideoPost(ctx context.Context, tenant, connection string, req domain.TikTokDirectVideoPostRequest) (*domain.TikTokDirectVideoPostResponse, error) {
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	tokens, err := u.ensureValidAccessToken(ctx, tenant, connection)
	if err != nil {
		return nil, err
	}
	// Older clients still receive a generated key. New clients persist their UUID before sending.
	if req.RequestID == "" {
		req.RequestID = uuid.NewString()
	}
	parsedRequest, err := uuid.Parse(req.RequestID)
	if err != nil {
		return nil, fmt.Errorf("%w: request_id must be a UUID", domain.ErrValidation)
	}
	req.RequestID = parsedRequest.String()
	req.SourceInfo.Source = strings.TrimSpace(req.SourceInfo.Source)
	original := req
	original.RequestID = ""
	raw, err := json.Marshal(original)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(raw)
	existing, err := u.repo.GetTikTokPublicationRequest(ctx, tenant, connection, req.RequestID)
	if err == nil {
		return replayTikTokPublication(existing, hash[:], tokens.ExternalAccountID)
	}
	if !errors.Is(err, domain.ErrPublicationNotFound) {
		return nil, err
	}
	creator, err := u.client.QueryCreatorInfo(ctx, tokens.AccessToken)
	if err != nil {
		return nil, err
	}
	if err := validateTikTokPostInfo(req.PostInfo, creator); err != nil {
		return nil, err
	}
	disabled := true
	if req.PostInfo.DisableComment == nil {
		req.PostInfo.DisableComment = &disabled
	}
	if req.PostInfo.DisableDuet == nil {
		req.PostInfo.DisableDuet = &disabled
	}
	if req.PostInfo.DisableStitch == nil {
		req.PostInfo.DisableStitch = &disabled
	}
	providerRequest := tiktok.DirectVideoPostRequest{
		PostInfo:   tiktok.DirectPostInfo{Title: req.PostInfo.Title, PrivacyLevel: req.PostInfo.PrivacyLevel, DisableDuet: req.PostInfo.DisableDuet, DisableComment: req.PostInfo.DisableComment, DisableStitch: req.PostInfo.DisableStitch, VideoCoverTimestampMS: req.PostInfo.VideoCoverTimestampMS, BrandContentToggle: req.PostInfo.BrandContentToggle, BrandOrganicToggle: req.PostInfo.BrandOrganicToggle, IsAIGC: req.PostInfo.IsAIGC},
		SourceInfo: tiktok.VideoSourceInfo{Source: req.SourceInfo.Source, VideoURL: req.SourceInfo.VideoURL, VideoSize: req.SourceInfo.VideoSize, ChunkSize: req.SourceInfo.ChunkSize, TotalChunkCount: req.SourceInfo.TotalChunkCount},
	}
	if err := tiktok.ValidateDirectVideoPost(providerRequest); err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrValidation, err)
	}
	attempt := &domain.TikTokPublication{ID: uuid.NewString(), TenantID: tenant, ConnectionID: connection, RequestID: req.RequestID, ExternalAccountID: tokens.ExternalAccountID, ActorID: req.ActorID, RequestHash: hash[:], Caption: req.PostInfo.Title, PrivacyLevel: req.PostInfo.PrivacyLevel, Source: req.SourceInfo.Source}
	created, err := u.repo.ReserveTikTokPublication(ctx, attempt)
	if err != nil {
		return nil, err
	}
	if !created {
		previous, err := u.repo.GetTikTokPublicationRequest(ctx, tenant, connection, req.RequestID)
		if err != nil {
			return nil, err
		}
		return replayTikTokPublication(previous, hash[:], tokens.ExternalAccountID)
	}
	// Once reserved, finish receipt storage even if the browser disconnects. Never retry init automatically.
	sendCtx, cancelSend := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
	result, sendErr := u.client.InitDirectVideoPost(sendCtx, tokens.AccessToken, providerRequest)
	cancelSend()
	state, publish, upload := "OUTCOME_UNKNOWN", "", ""
	if sendErr == nil && result != nil && strings.TrimSpace(result.PublishID) != "" {
		publish, upload = result.PublishID, result.UploadURL
		state = "PROCESSING_DOWNLOAD"
		if req.SourceInfo.Source == tiktok.SourceFileUpload {
			state = "PROCESSING_UPLOAD"
		}
	}
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelSave()
	if err := u.repo.FinishTikTokPublication(saveCtx, tenant, connection, req.RequestID, publish, upload, state); err != nil {
		u.logger.Error("TikTok publication receipt storage failed", "publication_id", attempt.ID)
		return nil, domain.ErrPublicationOutcomeUnknown
	}
	if state == "OUTCOME_UNKNOWN" {
		return nil, domain.ErrPublicationOutcomeUnknown
	}
	return &domain.TikTokDirectVideoPostResponse{RequestID: req.RequestID, PublishID: publish, UploadURL: upload}, nil
}

func replayTikTokPublication(p *domain.TikTokPublication, hash []byte, account string) (*domain.TikTokDirectVideoPostResponse, error) {
	if p == nil || p.ExternalAccountID != account {
		return nil, domain.ErrPublicationNotFound
	}
	if !bytes.Equal(p.RequestHash, hash) {
		return nil, domain.ErrPublicationConflict
	}
	if p.PublishID == "" {
		return nil, domain.ErrPublicationOutcomeUnknown
	}
	return &domain.TikTokDirectVideoPostResponse{RequestID: p.RequestID, PublishID: p.PublishID, UploadURL: p.UploadURL}, nil
}

func (u *tiktokUsecase) ListPublications(ctx context.Context, tenant, connection, cursor string) (*domain.TikTokPublicationPage, error) {
	if _, err := u.GetConnection(ctx, tenant, connection); err != nil {
		return nil, err
	}
	if cursor != "" {
		parsed, err := uuid.Parse(cursor)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid history cursor", domain.ErrValidation)
		}
		cursor = parsed.String()
	}
	return u.repo.ListTikTokPublications(ctx, tenant, connection, cursor)
}

func (u *tiktokUsecase) FetchPostStatus(ctx context.Context, tenant, connection string, req domain.TikTokPostStatusRequest) (*domain.TikTokPostStatusResponse, error) {
	if u.client == nil {
		return nil, domain.ErrTikTokNotConfigured
	}
	tokens, err := u.ensureValidAccessToken(ctx, tenant, connection)
	if err != nil {
		return nil, err
	}
	saved, err := u.repo.GetTikTokPublicationByPublishID(ctx, tenant, connection, req.PublishID)
	if err != nil && !errors.Is(err, domain.ErrPublicationNotFound) {
		return nil, err
	}
	if saved != nil && saved.ExternalAccountID != tokens.ExternalAccountID {
		return nil, domain.ErrPlatformAuthorizationRequired
	}
	allowed, err := u.repo.AcquireTikTokStatusRead(ctx, tokens.ExternalAccountID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.ErrTikTokDisplayRateLimited
	}
	observed := u.clock.Now()
	status, err := u.client.FetchPostStatus(ctx, tokens.AccessToken, req.PublishID)
	if err != nil {
		return nil, err
	}
	result := domain.TikTokPostStatusResponse{Status: status.Status, FailReason: status.FailReason, PubliclyAvailablePostID: tiktokPostIDs(status.PubliclyAvailablePostID), UploadedBytes: status.UploadedBytes, DownloadedBytes: status.DownloadedBytes}
	switch result.Status {
	case "PROCESSING_UPLOAD", "PROCESSING_DOWNLOAD", "SEND_TO_USER_INBOX", "PUBLISH_COMPLETE", "FAILED":
	default:
		return nil, fmt.Errorf("unrecognized TikTok post status")
	}
	if result.UploadedBytes < 0 || result.DownloadedBytes < 0 || len(result.FailReason) > 512 {
		return nil, fmt.Errorf("invalid TikTok post status payload")
	}
	// Receipts issued before this ledger remain queryable, with provider-side account authorization.
	if saved != nil {
		if err := u.repo.UpdateTikTokPublicationStatus(ctx, tenant, connection, req.PublishID, result, observed); err != nil {
			return nil, err
		}
		saved, err = u.repo.GetTikTokPublicationByPublishID(ctx, tenant, connection, req.PublishID)
		if err != nil {
			return nil, err
		}
		result = domain.TikTokPostStatusResponse{Status: saved.Status, FailReason: saved.FailReason, PubliclyAvailablePostID: saved.PostIDs, UploadedBytes: saved.UploadedBytes, DownloadedBytes: saved.DownloadedBytes}
	}
	return &result, nil
}
