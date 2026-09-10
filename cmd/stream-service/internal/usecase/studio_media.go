package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"mime"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	storagepkg "github.com/livento/livento/pkg/storage"
)

const (
	studioUploadLifetime  = 15 * time.Minute
	studioPreviewLifetime = time.Hour
	maxStudioImageBytes   = int64(20 << 20)
	maxStudioAudioBytes   = int64(100 << 20)
	maxStudioVideoBytes   = int64(1 << 30)
)

type studioMediaUsecase struct {
	assets  domain.SessionAssetRepository
	storage storagepkg.Client
	clock   Clock
}

func NewStudioMediaUsecase(assets domain.SessionAssetRepository, storage storagepkg.Client, clock Clock) domain.StudioMediaUsecase {
	if clock == nil {
		clock = realClock{}
	}
	return &studioMediaUsecase{assets: assets, storage: storage, clock: clock}
}

func (u *studioMediaUsecase) CreateUpload(ctx context.Context, tenantID, actorID string, req domain.CreateStudioMediaUploadRequest) (*domain.StudioMediaUploadTicket, error) {
	if u.storage == nil {
		return nil, domain.ErrMediaUploadDisabled
	}
	tenantID = strings.TrimSpace(tenantID)
	actorID = strings.TrimSpace(actorID)
	req.FileName = strings.TrimSpace(filepath.Base(req.FileName))
	req.ContentType = normalizeContentType(req.ContentType)
	if tenantID == "" || req.FileName == "" || utf8.RuneCountInString(req.FileName) > 255 {
		return nil, fmt.Errorf("%w: file_name is required and must be at most 255 characters", domain.ErrMediaUploadInvalid)
	}
	if !req.Type.Valid() || (req.Type != domain.ArtifactTypeImage && req.Type != domain.ArtifactTypeVideo && req.Type != domain.ArtifactTypeAudio) {
		return nil, fmt.Errorf("%w: type must be image, video or audio", domain.ErrMediaUploadInvalid)
	}
	if err := validateStudioMedia(req.Type, req.ContentType, req.SizeBytes); err != nil {
		return nil, err
	}

	artifactID := uuid.NewString()
	ext := strings.ToLower(filepath.Ext(req.FileName))
	if ext == "" || len(ext) > 10 {
		ext = extensionForContentType(req.ContentType)
	}
	objectKey := fmt.Sprintf("studio/%s/%s/source%s", tenantID, artifactID, ext)
	uploadURL, err := u.storage.GeneratePresignedUploadURL(ctx, objectKey, req.ContentType, studioUploadLifetime)
	if err != nil {
		return nil, err
	}
	now := u.clock.Now()
	artifact := &domain.GenerationArtifact{
		ID:         artifactID,
		TenantID:   tenantID,
		Type:       req.Type,
		StorageKey: objectKey,
		URL:        u.storage.GetFileURL(objectKey),
		Format:     strings.TrimPrefix(req.ContentType, strings.Split(req.ContentType, "/")[0]+"/"),
		Status:     domain.ArtifactStatusPending,
		Metadata: map[string]any{
			"source":       "studio_upload",
			"file_name":    req.FileName,
			"content_type": req.ContentType,
			"size_bytes":   req.SizeBytes,
			"created_by":   actorID,
		},
		CreatedAt: now,
	}
	if err := u.assets.CreateArtifact(ctx, artifact); err != nil {
		return nil, err
	}
	return &domain.StudioMediaUploadTicket{
		ArtifactID: artifactID,
		UploadURL:  uploadURL,
		Headers:    map[string]string{"Content-Type": req.ContentType},
		ExpiresAt:  now.Add(studioUploadLifetime),
	}, nil
}

func (u *studioMediaUsecase) CompleteUpload(ctx context.Context, tenantID, artifactID string, req domain.CompleteStudioMediaUploadRequest) (*domain.GenerationArtifact, error) {
	if u.storage == nil {
		return nil, domain.ErrMediaUploadDisabled
	}
	artifact, err := u.assets.GetArtifact(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(artifactID))
	if err != nil {
		return nil, err
	}
	if artifact.Metadata["source"] != "studio_upload" {
		return nil, fmt.Errorf("%w: artifact is not a studio upload", domain.ErrMediaUploadInvalid)
	}
	if req.DurationMS != nil && (*req.DurationMS < 0 || *req.DurationMS > int((24*time.Hour)/time.Millisecond)) {
		return nil, fmt.Errorf("%w: duration_ms must be between 0 and 24 hours", domain.ErrMediaUploadInvalid)
	}
	req.ChecksumSHA256 = strings.ToLower(strings.TrimSpace(req.ChecksumSHA256))
	if req.ChecksumSHA256 != "" && !validSHA256(req.ChecksumSHA256) {
		return nil, fmt.Errorf("%w: checksum_sha256 must contain 64 hexadecimal characters", domain.ErrMediaUploadInvalid)
	}
	object, err := u.storage.HeadObject(ctx, artifact.StorageKey)
	if err != nil {
		return nil, fmt.Errorf("%w: uploaded object is not available", domain.ErrMediaUploadInvalid)
	}
	expectedSize, _ := numberAsInt64(artifact.Metadata["size_bytes"])
	if expectedSize <= 0 || object.Size != expectedSize {
		return nil, fmt.Errorf("%w: uploaded size does not match the declared file size", domain.ErrMediaUploadInvalid)
	}
	expectedContentType, _ := artifact.Metadata["content_type"].(string)
	if got := normalizeContentType(object.ContentType); got != "" && expectedContentType != "" && got != expectedContentType {
		return nil, fmt.Errorf("%w: uploaded content type does not match", domain.ErrMediaUploadInvalid)
	}
	return u.assets.CompleteArtifactUpload(ctx, tenantID, artifactID, req.DurationMS, req.ChecksumSHA256, map[string]any{
		"uploaded_at": u.clock.Now().UTC().Format(time.RFC3339Nano),
		"etag":        object.ETag,
	})
}

func (u *studioMediaUsecase) ListLibrary(ctx context.Context, tenantID string, limit int) ([]*domain.GenerationArtifact, error) {
	artifacts, err := u.assets.ListLibraryArtifacts(ctx, strings.TrimSpace(tenantID), limit)
	if err != nil {
		return nil, err
	}
	if u.storage == nil {
		return artifacts, nil
	}
	for _, artifact := range artifacts {
		previewURL, signErr := u.storage.GeneratePresignedDownloadURL(ctx, artifact.StorageKey, studioPreviewLifetime)
		if signErr != nil {
			return nil, signErr
		}
		artifact.URL = previewURL
	}
	return artifacts, nil
}

func validateStudioMedia(kind domain.ArtifactType, contentType string, size int64) error {
	allowed := map[domain.ArtifactType]map[string]bool{
		domain.ArtifactTypeImage: {"image/jpeg": true, "image/png": true, "image/webp": true, "image/avif": true},
		domain.ArtifactTypeVideo: {"video/mp4": true, "video/webm": true, "video/quicktime": true},
		domain.ArtifactTypeAudio: {"audio/mpeg": true, "audio/mp4": true, "audio/wav": true, "audio/x-wav": true, "audio/ogg": true, "audio/webm": true},
	}
	if !allowed[kind][contentType] {
		return fmt.Errorf("%w: unsupported %s content type %q", domain.ErrMediaUploadInvalid, kind, contentType)
	}
	maximum := maxStudioImageBytes
	if kind == domain.ArtifactTypeVideo {
		maximum = maxStudioVideoBytes
	} else if kind == domain.ArtifactTypeAudio {
		maximum = maxStudioAudioBytes
	}
	if size <= 0 || size > maximum {
		return fmt.Errorf("%w: file size must be between 1 byte and %d bytes", domain.ErrMediaUploadInvalid, maximum)
	}
	return nil
}

func normalizeContentType(value string) string {
	parsed, _, err := mime.ParseMediaType(strings.TrimSpace(value))
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed)
}

func extensionForContentType(contentType string) string {
	extensions, _ := mime.ExtensionsByType(contentType)
	if len(extensions) == 0 {
		return ""
	}
	return strings.ToLower(extensions[0])
}

func validSHA256(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func numberAsInt64(value any) (int64, bool) {
	switch typed := value.(type) {
	case float64:
		return int64(typed), true
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	default:
		return 0, false
	}
}
