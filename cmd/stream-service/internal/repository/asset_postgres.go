package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

const artifactColumns = `
	id, tenant_id, job_id, type, storage_key, url, format,
	duration_ms, frame_index, timestamp_ms, checksum_sha256,
	status, metadata, created_at`

const attachmentColumns = `
	a.id, a.tenant_id, a.session_id, a.artifact_id, a.role, a.sort_order,
	a.playback_config, a.attached_by, a.attached_at`

type postgresAssetRepo struct {
	db *pgxpool.Pool
}

func NewPostgresAssetRepository(db *pgxpool.Pool) domain.SessionAssetRepository {
	return &postgresAssetRepo{db: db}
}

func (r *postgresAssetRepo) CreateArtifact(ctx context.Context, artifact *domain.GenerationArtifact) error {
	metadata, err := json.Marshal(artifact.Metadata)
	if err != nil {
		return fmt.Errorf("encode artifact metadata: %w", err)
	}
	_, err = r.db.Exec(ctx, `
		INSERT INTO generation_artifacts (
			id, tenant_id, job_id, type, storage_key, url, format,
			duration_ms, checksum_sha256, status, metadata, created_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		artifact.ID,
		artifact.TenantID,
		nullableString(artifact.JobID),
		artifact.Type,
		artifact.StorageKey,
		artifact.URL,
		nullableString(artifact.Format),
		artifact.DurationMS,
		nullableString(artifact.ChecksumSHA256),
		artifact.Status,
		metadata,
		artifact.CreatedAt,
	)
	return err
}

func (r *postgresAssetRepo) GetArtifact(ctx context.Context, tenantID, artifactID string) (*domain.GenerationArtifact, error) {
	query := fmt.Sprintf("SELECT %s FROM generation_artifacts WHERE tenant_id = $1 AND id = $2", artifactColumns)
	artifact, err := scanArtifact(r.db.QueryRow(ctx, query, tenantID, artifactID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrArtifactNotFound
		}
		return nil, err
	}
	return artifact, nil
}

func (r *postgresAssetRepo) ListLibraryArtifacts(ctx context.Context, tenantID string, limit int) ([]*domain.GenerationArtifact, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	query := fmt.Sprintf(`
		SELECT %s FROM generation_artifacts
		WHERE tenant_id = $1
		  AND status = 'ready'
		  AND type IN ('image', 'video', 'audio')
		ORDER BY created_at DESC
		LIMIT $2`, artifactColumns)
	rows, err := r.db.Query(ctx, query, tenantID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	artifacts := make([]*domain.GenerationArtifact, 0)
	for rows.Next() {
		artifact, scanErr := scanArtifact(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, rows.Err()
}

func (r *postgresAssetRepo) CompleteArtifactUpload(ctx context.Context, tenantID, artifactID string, durationMS *int, checksumSHA256 string, metadata map[string]any) (*domain.GenerationArtifact, error) {
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return nil, fmt.Errorf("encode artifact completion metadata: %w", err)
	}
	query := fmt.Sprintf(`
		UPDATE generation_artifacts
		SET status = 'ready',
			duration_ms = COALESCE($3, duration_ms),
			checksum_sha256 = COALESCE(NULLIF($4, ''), checksum_sha256),
			metadata = metadata || $5::jsonb
		WHERE tenant_id = $1 AND id = $2 AND status IN ('pending', 'ready')
		RETURNING %s`, artifactColumns)
	artifact, err := scanArtifact(r.db.QueryRow(ctx, query, tenantID, artifactID, durationMS, checksumSHA256, metadataJSON))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrArtifactNotFound
		}
		return nil, err
	}
	return artifact, nil
}

func (r *postgresAssetRepo) GetRecordingArtifactByEgressID(ctx context.Context, tenantID, egressID string) (*domain.GenerationArtifact, error) {
	query := fmt.Sprintf(`
		SELECT %s FROM generation_artifacts
		WHERE tenant_id = $1
		  AND metadata->>'source' = 'livekit_recording'
		  AND metadata->>'egress_id' = $2
		ORDER BY created_at DESC
		LIMIT 1`, artifactColumns)
	artifact, err := scanArtifact(r.db.QueryRow(ctx, query, tenantID, egressID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrArtifactNotFound
		}
		return nil, err
	}
	return artifact, nil
}

func (r *postgresAssetRepo) ListPendingRecordingArtifacts(ctx context.Context, limit int) ([]*domain.GenerationArtifact, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	query := fmt.Sprintf(`
		SELECT %s FROM generation_artifacts
		WHERE status = 'pending'
		  AND metadata->>'source' = 'livekit_recording'
		  AND COALESCE(metadata->>'egress_id', '') <> ''
		  AND COALESCE(metadata->>'stream_session_id', '') <> ''
		ORDER BY created_at ASC
		LIMIT $1`, artifactColumns)
	rows, err := r.db.Query(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	artifacts := make([]*domain.GenerationArtifact, 0)
	for rows.Next() {
		artifact, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, rows.Err()
}

func (r *postgresAssetRepo) UpdateRecordingArtifactStatus(ctx context.Context, tenantID, artifactID string, status domain.ArtifactStatus, metadata map[string]any) error {
	if status != domain.ArtifactStatusFailed && status != domain.ArtifactStatusArchived {
		return fmt.Errorf("%w: unsupported recording artifact status", domain.ErrValidation)
	}
	metadataJSON, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	tag, err := r.db.Exec(ctx, `
		UPDATE generation_artifacts
		SET status = $3, metadata = metadata || $4::jsonb
		WHERE tenant_id = $1 AND id = $2 AND status = 'pending'
		  AND metadata->>'source' = 'livekit_recording'`, tenantID, artifactID, status, metadataJSON)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrArtifactNotFound
	}
	return nil
}

func (r *postgresAssetRepo) ListArtifactsByJob(ctx context.Context, tenantID, jobID string) ([]*domain.GenerationArtifact, error) {
	query := fmt.Sprintf(`
		SELECT %s FROM generation_artifacts
		WHERE tenant_id = $1 AND job_id = $2
		ORDER BY created_at ASC, frame_index ASC NULLS LAST`, artifactColumns)

	rows, err := r.db.Query(ctx, query, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var artifacts []*domain.GenerationArtifact
	for rows.Next() {
		artifact, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, rows.Err()
}

func (r *postgresAssetRepo) AttachAsset(ctx context.Context, attachment *domain.SessionAssetAttachment) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockEditableAssetSession(ctx, tx, attachment.TenantID, attachment.SessionID); err != nil {
		return err
	}
	if err := insertSessionAsset(ctx, tx, attachment); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *postgresAssetRepo) AttachAssetsAtomically(ctx context.Context, tenantID, sessionID string, attachments []*domain.SessionAssetAttachment) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockEditableAssetSession(ctx, tx, tenantID, sessionID); err != nil {
		return err
	}
	for _, attachment := range attachments {
		if attachment == nil || attachment.TenantID != tenantID || attachment.SessionID != sessionID {
			return fmt.Errorf("%w: attachment batch does not match session", domain.ErrValidation)
		}
		if err := insertSessionAsset(ctx, tx, attachment); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func lockEditableAssetSession(ctx context.Context, tx pgx.Tx, tenantID, sessionID string) error {
	var status domain.StreamStatus
	err := tx.QueryRow(ctx, `
		SELECT status FROM stream_sessions
		WHERE tenant_id = $1 AND id = $2
		FOR UPDATE`, tenantID, sessionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrSessionNotFound
	}
	if err != nil {
		return err
	}
	if !domain.SessionAllowsAssetChanges(status) {
		return fmt.Errorf("%w: status=%s", domain.ErrSessionNotEditable, status)
	}
	return nil
}

func insertSessionAsset(ctx context.Context, tx pgx.Tx, attachment *domain.SessionAssetAttachment) error {
	playbackJSON, err := marshalPlaybackConfig(attachment.PlaybackConfig)
	if err != nil {
		return err
	}

	query := `
		INSERT INTO stream_session_assets (
			id, tenant_id, session_id, artifact_id, role, sort_order,
			playback_config, attached_by, attached_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`

	_, err = tx.Exec(ctx, query,
		attachment.ID,
		attachment.TenantID,
		attachment.SessionID,
		attachment.ArtifactID,
		attachment.Role,
		attachment.SortOrder,
		playbackJSON,
		nullableString(attachment.AttachedBy),
		attachment.AttachedAt,
	)
	return err
}

func (r *postgresAssetRepo) GetAttachment(ctx context.Context, tenantID, sessionID, attachmentID string) (*domain.SessionAssetAttachment, error) {
	query := fmt.Sprintf(`
		SELECT %s, %s
		FROM stream_session_assets a
		INNER JOIN generation_artifacts g ON g.id = a.artifact_id AND g.tenant_id = a.tenant_id
		WHERE a.tenant_id = $1 AND a.session_id = $2 AND a.id = $3 AND a.detached_at IS NULL`,
		attachmentColumns, artifactColumnsWithPrefix("g"))

	row := r.db.QueryRow(ctx, query, tenantID, sessionID, attachmentID)
	attachment, err := scanAttachmentWithArtifact(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrAttachmentNotFound
		}
		return nil, err
	}
	return attachment, nil
}

func (r *postgresAssetRepo) ListSessionAssets(ctx context.Context, tenantID, sessionID string) ([]*domain.SessionAssetAttachment, error) {
	query := fmt.Sprintf(`
		SELECT %s, %s
		FROM stream_session_assets a
		INNER JOIN generation_artifacts g ON g.id = a.artifact_id AND g.tenant_id = a.tenant_id
		WHERE a.tenant_id = $1 AND a.session_id = $2 AND a.detached_at IS NULL
		ORDER BY a.sort_order ASC, a.attached_at ASC`,
		attachmentColumns, artifactColumnsWithPrefix("g"))

	rows, err := r.db.Query(ctx, query, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var attachments []*domain.SessionAssetAttachment
	for rows.Next() {
		attachment, err := scanAttachmentWithArtifact(rows)
		if err != nil {
			return nil, err
		}
		attachments = append(attachments, attachment)
	}
	return attachments, rows.Err()
}

func (r *postgresAssetRepo) IsArtifactAttached(ctx context.Context, tenantID, sessionID, artifactID string) (bool, error) {
	query := `
		SELECT EXISTS(
			SELECT 1 FROM stream_session_assets
			WHERE tenant_id = $1 AND session_id = $2 AND artifact_id = $3 AND detached_at IS NULL
		)`
	var exists bool
	err := r.db.QueryRow(ctx, query, tenantID, sessionID, artifactID).Scan(&exists)
	return exists, err
}

func (r *postgresAssetRepo) UpdateAttachment(ctx context.Context, attachment *domain.SessionAssetAttachment) error {
	playbackJSON, err := marshalPlaybackConfig(attachment.PlaybackConfig)
	if err != nil {
		return err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockEditableAssetSession(ctx, tx, attachment.TenantID, attachment.SessionID); err != nil {
		return err
	}

	query := `
		UPDATE stream_session_assets
		SET role = $4, sort_order = $5, playback_config = $6
		WHERE tenant_id = $1 AND session_id = $2 AND id = $3 AND detached_at IS NULL`

	tag, err := tx.Exec(ctx, query,
		attachment.TenantID,
		attachment.SessionID,
		attachment.ID,
		attachment.Role,
		attachment.SortOrder,
		playbackJSON,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrAttachmentNotFound
	}
	return tx.Commit(ctx)
}

func (r *postgresAssetRepo) DetachAsset(ctx context.Context, tenantID, sessionID, attachmentID string, detachedAt time.Time) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockEditableAssetSession(ctx, tx, tenantID, sessionID); err != nil {
		return err
	}
	query := `
		UPDATE stream_session_assets
		SET detached_at = $4
		WHERE tenant_id = $1 AND session_id = $2 AND id = $3 AND detached_at IS NULL`

	tag, err := tx.Exec(ctx, query, tenantID, sessionID, attachmentID, detachedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrAttachmentNotFound
	}
	return tx.Commit(ctx)
}

func artifactColumnsWithPrefix(prefix string) string {
	return fmt.Sprintf(`
		%s.id, %s.tenant_id, %s.job_id, %s.type, %s.storage_key, %s.url, %s.format,
		%s.duration_ms, %s.frame_index, %s.timestamp_ms, %s.checksum_sha256,
		%s.status, %s.metadata, %s.created_at`,
		prefix, prefix, prefix, prefix, prefix, prefix, prefix,
		prefix, prefix, prefix, prefix,
		prefix, prefix, prefix)
}

type scannable interface {
	Scan(dest ...any) error
}

func scanArtifact(row scannable) (*domain.GenerationArtifact, error) {
	var artifact domain.GenerationArtifact
	var jobID, format, checksum sql.NullString
	var durationMS, frameIndex, timestampMS sql.NullInt32
	var metadataJSON []byte

	err := row.Scan(
		&artifact.ID,
		&artifact.TenantID,
		&jobID,
		&artifact.Type,
		&artifact.StorageKey,
		&artifact.URL,
		&format,
		&durationMS,
		&frameIndex,
		&timestampMS,
		&checksum,
		&artifact.Status,
		&metadataJSON,
		&artifact.CreatedAt,
	)
	if err != nil {
		return nil, err
	}

	artifact.JobID = jobID.String
	artifact.Format = format.String
	artifact.ChecksumSHA256 = checksum.String
	if durationMS.Valid {
		v := int(durationMS.Int32)
		artifact.DurationMS = &v
	}
	if frameIndex.Valid {
		v := int(frameIndex.Int32)
		artifact.FrameIndex = &v
	}
	if timestampMS.Valid {
		v := int(timestampMS.Int32)
		artifact.TimestampMS = &v
	}
	artifact.Metadata, err = unmarshalMetadata(metadataJSON)
	if err != nil {
		return nil, err
	}
	return &artifact, nil
}

func scanAttachmentWithArtifact(row scannable) (*domain.SessionAssetAttachment, error) {
	var attachment domain.SessionAssetAttachment
	var attachedBy sql.NullString
	var playbackJSON []byte
	var artifact domain.GenerationArtifact
	var jobID, format, checksum sql.NullString
	var durationMS, frameIndex, timestampMS sql.NullInt32
	var metadataJSON []byte

	err := row.Scan(
		&attachment.ID,
		&attachment.TenantID,
		&attachment.SessionID,
		&attachment.ArtifactID,
		&attachment.Role,
		&attachment.SortOrder,
		&playbackJSON,
		&attachedBy,
		&attachment.AttachedAt,
		&artifact.ID,
		&artifact.TenantID,
		&jobID,
		&artifact.Type,
		&artifact.StorageKey,
		&artifact.URL,
		&format,
		&durationMS,
		&frameIndex,
		&timestampMS,
		&checksum,
		&artifact.Status,
		&metadataJSON,
		&artifact.CreatedAt,
	)
	if err != nil {
		return nil, err
	}

	attachment.AttachedBy = attachedBy.String
	if err := decodeStoredPlaybackConfig(playbackJSON, &attachment.PlaybackConfig); err != nil {
		return nil, err
	}

	artifact.JobID = jobID.String
	artifact.Format = format.String
	artifact.ChecksumSHA256 = checksum.String
	if durationMS.Valid {
		v := int(durationMS.Int32)
		artifact.DurationMS = &v
	}
	if frameIndex.Valid {
		v := int(frameIndex.Int32)
		artifact.FrameIndex = &v
	}
	if timestampMS.Valid {
		v := int(timestampMS.Int32)
		artifact.TimestampMS = &v
	}
	artifact.Metadata, err = unmarshalMetadata(metadataJSON)
	if err != nil {
		return nil, err
	}
	attachment.Artifact = &artifact
	return &attachment, nil
}

func decodeStoredPlaybackConfig(raw []byte, cfg *domain.PlaybackConfig) error {
	if err := json.Unmarshal(raw, cfg); err != nil {
		return fmt.Errorf("decode playback_config: %w", err)
	}
	// Older rows may lack focus coordinates. Center each missing axis while preserving explicit coordinates.
	if fit := cfg.Fit; fit != nil {
		const centerPct = 50.0
		if fit.FocusXPct == nil {
			fit.FocusXPct = new(centerPct)
		}
		if fit.FocusYPct == nil {
			fit.FocusYPct = new(centerPct)
		}
	}
	return nil
}

func marshalPlaybackConfig(cfg domain.PlaybackConfig) ([]byte, error) {
	if cfg == (domain.PlaybackConfig{}) {
		return []byte("{}"), nil
	}
	return json.Marshal(cfg)
}

func unmarshalMetadata(raw []byte) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var metadata map[string]any
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return nil, err
	}
	return metadata, nil
}
