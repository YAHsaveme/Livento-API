package usecase

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	lkproto "github.com/livekit/protocol/livekit"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	liventoLiveKit "github.com/livento/livento/pkg/livekit"
	"io"
	"net/url"
	"strings"
	"time"
)

func (u *liveKitRuntimeUsecase) signStudioLayoutToken(claims studioLayoutTokenClaims) (string, error) {
	if len(u.studioLayoutSigningSecret) < 32 {
		return "", domain.ErrStudioLayoutUnavailable
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	key := sha256.Sum256(u.studioLayoutSigningSecret)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, payload, nil)
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (u *liveKitRuntimeUsecase) verifyStudioLayoutToken(token, scope string) (studioLayoutTokenClaims, error) {
	var claims studioLayoutTokenClaims
	if len(u.studioLayoutSigningSecret) < 32 {
		return claims, domain.ErrStudioLayoutTokenInvalid
	}
	sealed, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return claims, domain.ErrStudioLayoutTokenInvalid
	}
	key := sha256.Sum256(u.studioLayoutSigningSecret)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return claims, domain.ErrStudioLayoutTokenInvalid
	}
	aead, err := cipher.NewGCM(block)
	if err != nil || len(sealed) <= aead.NonceSize() {
		return claims, domain.ErrStudioLayoutTokenInvalid
	}
	payload, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
	if err != nil || json.Unmarshal(payload, &claims) != nil || claims.TenantID == "" || claims.StreamSessionID == "" || claims.ExpiresAt <= u.clock.Now().Unix() || claims.Scope != scope {
		return studioLayoutTokenClaims{}, domain.ErrStudioLayoutTokenInvalid
	}
	return claims, nil
}

func (u *liveKitRuntimeUsecase) layoutAssetURL(ctx context.Context, artifact *domain.GenerationArtifact) (string, error) {
	if artifact == nil || artifact.Status != domain.ArtifactStatusReady {
		return "", nil
	}
	if strings.TrimSpace(artifact.StorageKey) != "" && u.layoutStorage != nil {
		return u.layoutStorage.GeneratePresignedDownloadURL(ctx, artifact.StorageKey, studioAssetURLTTL)
	}
	parsed, err := url.Parse(strings.TrimSpace(artifact.URL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", nil
	}
	return parsed.String(), nil
}

func isStudioCompositionAsset(attachment *domain.SessionAssetAttachment) bool {
	if attachment == nil || attachment.Artifact == nil || attachment.Artifact.Status != domain.ArtifactStatusReady {
		return false
	}
	switch attachment.Role {
	case domain.RoleBackground, domain.RolePrimaryVideo, domain.RoleIntro, domain.RoleOutro,
		domain.RoleOverlay, domain.RoleProductShowcase, domain.RoleAudioTrack:
		return true
	default:
		return false
	}
}

func studioAssetDisplayName(artifact *domain.GenerationArtifact) string {
	if artifact == nil || artifact.Metadata == nil {
		return ""
	}
	name, _ := artifact.Metadata["file_name"].(string)
	return strings.TrimSpace(name)
}

func (u *liveKitRuntimeUsecase) ListEgress(ctx context.Context, tenantID, sessionID string, activeOnly bool) ([]domain.LiveKitEgressInfo, error) {
	session, err := u.loadEgressControlSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	roomName, err := u.roomName(ctx, session)
	if err != nil {
		return nil, err
	}
	items, err := u.runtimeClient().ListEgress(ctx, liventoLiveKit.EgressListOptions{
		RoomName: roomName,
		Active:   activeOnly,
	})
	if err != nil {
		return nil, err
	}
	responses := make([]domain.LiveKitEgressInfo, 0, len(items))
	for _, item := range items {
		mapped := mapLiveKitEgress(item)
		u.reconcileRecordingArtifact(ctx, session.TenantID, mapped)
		responses = append(responses, *mapped)
	}
	return responses, nil
}

func (u *liveKitRuntimeUsecase) ReconcilePendingRecordings(ctx context.Context, limit int) error {
	repository, ok := u.assets.(domain.RecordingArtifactLifecycleRepository)
	if !ok || u.client == nil {
		return nil
	}
	artifacts, err := repository.ListPendingRecordingArtifacts(ctx, limit)
	if err != nil {
		return err
	}
	var reconcileErrors []error
	for _, artifact := range artifacts {
		if artifact == nil {
			continue
		}
		sessionID := aiMetadataString(artifact.Metadata, "stream_session_id")
		egressID := aiMetadataString(artifact.Metadata, "egress_id")
		if sessionID == "" || egressID == "" {
			continue
		}
		if _, err := u.sessions.GetSession(ctx, artifact.TenantID, sessionID); err != nil {
			reconcileErrors = append(reconcileErrors, err)
			continue
		}
		items, err := u.runtimeClient().ListEgress(ctx, liventoLiveKit.EgressListOptions{EgressID: egressID})
		if err != nil {
			reconcileErrors = append(reconcileErrors, err)
			continue
		}
		for _, item := range items {
			u.reconcileRecordingArtifact(ctx, artifact.TenantID, mapLiveKitEgress(item))
		}
	}
	return errors.Join(reconcileErrors...)
}

func (u *liveKitRuntimeUsecase) reconcileRecordingArtifact(ctx context.Context, tenantID string, egress *domain.LiveKitEgressInfo) {
	if u.assets == nil || egress == nil || strings.TrimSpace(egress.EgressID) == "" {
		return
	}
	artifact, err := u.assets.GetRecordingArtifactByEgressID(ctx, tenantID, egress.EgressID)
	if err != nil {
		return
	}
	egress.RecordingArtifactID = artifact.ID
	if artifact.Status == domain.ArtifactStatusReady || artifact.Status == domain.ArtifactStatusFailed {
		return
	}
	if egress.Status == lkproto.EgressStatus_EGRESS_FAILED.String() ||
		egress.Status == lkproto.EgressStatus_EGRESS_ABORTED.String() ||
		egress.Status == lkproto.EgressStatus_EGRESS_LIMIT_REACHED.String() {
		if repository, ok := u.assets.(domain.RecordingArtifactLifecycleRepository); ok {
			_ = repository.UpdateRecordingArtifactStatus(ctx, tenantID, artifact.ID, domain.ArtifactStatusFailed, map[string]any{
				"failed_at":     u.clock.Now().UTC().Format(time.RFC3339Nano),
				"egress_status": egress.Status,
				"egress_error":  egress.Error,
			})
		}
		return
	}
	if egress.Status != lkproto.EgressStatus_EGRESS_COMPLETE.String() || len(egress.FileResults) == 0 || u.layoutStorage == nil {
		return
	}
	file := egress.FileResults[0]
	if file.Size <= 0 || strings.TrimSpace(file.Location) == "" || strings.TrimSpace(artifact.StorageKey) == "" {
		return
	}
	object, err := u.layoutStorage.HeadObject(ctx, artifact.StorageKey)
	if err != nil || object.Size <= 0 || object.Size != file.Size {
		return
	}
	var durationMS *int
	if egress.StartedAt != nil && egress.EndedAt != nil && egress.EndedAt.After(*egress.StartedAt) {
		value := int(egress.EndedAt.Sub(*egress.StartedAt) / time.Millisecond)
		durationMS = &value
	}
	_, _ = u.assets.CompleteArtifactUpload(ctx, tenantID, artifact.ID, durationMS, "", map[string]any{
		"completed_at":    u.clock.Now().Format(time.RFC3339Nano),
		"size_bytes":      object.Size,
		"egress_location": file.Location,
		"etag":            object.ETag,
	})
}

func (u *liveKitRuntimeUsecase) StopEgress(ctx context.Context, tenantID, sessionID, actorID, egressID string) (*domain.LiveKitEgressInfo, error) {
	session, err := u.loadEgressControlSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if err := u.assertSessionEgress(ctx, session, egressID); err != nil {
		return nil, err
	}
	info, err := u.runtimeClient().StopEgress(ctx, egressID)
	if err != nil {
		return nil, err
	}
	mapped := mapLiveKitEgress(info)
	u.reconcileRecordingArtifact(ctx, tenantID, mapped)
	return mapped, nil
}

func (u *liveKitRuntimeUsecase) UpdateEgressStream(ctx context.Context, tenantID, sessionID, actorID, egressID string, req domain.LiveKitUpdateStreamRequest) (*domain.LiveKitEgressInfo, error) {
	if !u.allowDirectOutputSecrets && (len(req.AddOutputURLs) > 0 || len(req.RemoveOutputURLs) > 0) {
		return nil, domain.ErrDirectOutputSecretsDisabled
	}
	session, err := u.loadRuntimeSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if p0, err := u.isFacebookP0(ctx, session); err != nil {
		return nil, err
	} else if p0 {
		return nil, domain.ErrServerOrchestratedEgress
	}
	if err := u.assertSessionEgress(ctx, session, egressID); err != nil {
		return nil, err
	}
	addURLs, err := u.resolveDestinationURLs(ctx, tenantID, req.AddDestinationIDs)
	if err != nil {
		return nil, err
	}
	removeURLs, err := u.resolveDestinationURLs(ctx, tenantID, req.RemoveDestinationIDs)
	if err != nil {
		return nil, err
	}
	info, err := u.runtimeClient().UpdateStream(ctx, liventoLiveKit.UpdateStreamOptions{
		EgressID:         egressID,
		AddOutputURLs:    append(addURLs, req.AddOutputURLs...),
		RemoveOutputURLs: append(removeURLs, req.RemoveOutputURLs...),
	})
	if err != nil {
		return nil, err
	}
	return mapLiveKitEgress(info), nil
}

func (u *liveKitRuntimeUsecase) assertSessionEgress(ctx context.Context, session *domain.StreamSession, egressID string) error {
	egressID = strings.TrimSpace(egressID)
	if egressID == "" {
		return domain.ErrEgressNotFound
	}
	roomName, err := u.roomName(ctx, session)
	if err != nil {
		return err
	}
	items, err := u.runtimeClient().ListEgress(ctx, liventoLiveKit.EgressListOptions{RoomName: roomName})
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.GetEgressId() == egressID {
			return nil
		}
	}
	return domain.ErrEgressNotFound
}

func (u *liveKitRuntimeUsecase) resolveDestinationURLs(
	ctx context.Context,
	tenantID string,
	destinationIDs []string,
) ([]string, error) {
	if len(destinationIDs) == 0 {
		return nil, nil
	}
	if u.destinationResolver == nil {
		return nil, domain.ErrBroadcastDestinationUnavailable
	}
	return u.destinationResolver.ResolveBroadcastDestinationURLs(ctx, tenantID, destinationIDs)
}

func (u *liveKitRuntimeUsecase) loadRuntimeSession(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, error) {
	session, err := u.loadEgressControlSession(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if session.Status.Terminal() || session.Status == domain.StatusCanceled {
		return nil, domain.ErrTerminalSession
	}
	return session, nil
}

// Recovery controls must remain available after the business session becomes
// terminal so operators can stop orphaned egress and reconcile recordings.
func (u *liveKitRuntimeUsecase) loadEgressControlSession(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, error) {
	return u.sessions.GetSession(ctx, tenantID, sessionID)
}

func (u *liveKitRuntimeUsecase) runtimeClient() liveKitRuntimeClient {
	if u.client == nil {
		return unavailableLiveKitRuntime{}
	}
	return u.client
}

func (u *liveKitRuntimeUsecase) roomName(ctx context.Context, session *domain.StreamSession) (string, error) {
	if u.roomResolver == nil {
		return liventoLiveKit.RoomNameForSession(session.ID), nil
	}
	roomName, err := u.roomResolver.ResolveRoomName(ctx, session.TenantID, session.ID)
	if err == nil {
		return roomName, nil
	}
	if errors.Is(err, domain.ErrAIRuntimeRoomNotFound) {
		return liventoLiveKit.RoomNameForSession(session.ID), nil
	}
	return "", err
}

type unavailableLiveKitRuntime struct{}

func (unavailableLiveKitRuntime) Host() string { return "" }

func (unavailableLiveKitRuntime) EnsureRoom(context.Context, liventoLiveKit.RoomOptions) (*lkproto.Room, error) {
	return nil, domain.ErrMediaRuntimeUnavailable
}
