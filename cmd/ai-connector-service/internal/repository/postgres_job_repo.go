package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// ──────────────────────────────────────────────────────────────────────────────
// Column list helpers (keeps INSERT/SELECT in sync)
// ──────────────────────────────────────────────────────────────────────────────

const jobColumns = `
	id,
	tenant_id,
	session_id,
	ai_host_id,
	script_id,
	idempotency_key,
	status,
	ai_job_id,
	callback_url,
	input,
	generation_config,
	upload_targets,
	error_message,
	submitted_at,
	completed_at,
	metadata,
	created_by,
	created_at,
	updated_at`

const artifactColumns = `
	id,
	tenant_id,
	job_id,
	type,
	storage_key,
	url,
	format,
	duration_ms,
	frame_index,
	timestamp_ms,
	checksum_sha256,
	metadata,
	created_at`

// ──────────────────────────────────────────────────────────────────────────────
// Repository implementation
// ──────────────────────────────────────────────────────────────────────────────

type postgresJobRepo struct {
	db *pgxpool.Pool
}

// NewPostgresJobRepository returns a GenerationJobRepository backed by PostgreSQL.
func NewPostgresJobRepository(db *pgxpool.Pool) domain.GenerationJobRepository {
	return &postgresJobRepo{db: db}
}

// ──────────────────────────────────────────────────────────────────────────────
// Job CRUD
// ──────────────────────────────────────────────────────────────────────────────

func (r *postgresJobRepo) CreateJob(ctx context.Context, job *domain.GenerationJob) error {
	inputJSON, err := marshalJSON(job.Input)
	if err != nil {
		return fmt.Errorf("marshal input: %w", err)
	}
	configJSON, err := marshalJSON(job.GenerationConfig)
	if err != nil {
		return fmt.Errorf("marshal generation_config: %w", err)
	}
	targetsJSON, err := marshalJSON(job.UploadTargets)
	if err != nil {
		return fmt.Errorf("marshal upload_targets: %w", err)
	}
	metaJSON, err := marshalJSON(job.Metadata)
	if err != nil {
		return fmt.Errorf("marshal metadata: %w", err)
	}

	query := `
		INSERT INTO generation_jobs (
			id, tenant_id, session_id, ai_host_id, script_id, idempotency_key,
			status, ai_job_id, callback_url, input, generation_config, upload_targets,
			error_message, submitted_at, completed_at, metadata, created_by,
			created_at, updated_at
		) VALUES (
			$1,$2,$3,$4,$5,$6,
			$7,$8,$9,$10,$11,$12,
			$13,$14,$15,$16,$17,
			$18,$19
		)`

	_, err = r.db.Exec(ctx, query,
		job.ID,
		job.TenantID,
		nullableString(job.SessionID),
		nullableString(job.AIHostID),
		nullableString(job.ScriptID),
		job.IdempotencyKey,
		string(job.Status),
		nullableString(job.AIJobID),
		nullableString(job.CallbackURL),
		inputJSON,
		configJSON,
		targetsJSON,
		nullableString(job.ErrorMessage),
		job.SubmittedAt,
		job.CompletedAt,
		metaJSON,
		job.CreatedBy,
		job.CreatedAt,
		job.UpdatedAt,
	)
	if err != nil {
		if isDuplicateKeyError(err) {
			return domain.ErrJobAlreadyExists
		}
		return fmt.Errorf("create generation job: %w", err)
	}
	return nil
}

func (r *postgresJobRepo) GetJobByID(ctx context.Context, tenantID, jobID string) (*domain.GenerationJob, error) {
	query := `SELECT ` + jobColumns + ` FROM generation_jobs WHERE id = $1 AND tenant_id = $2`
	row := r.db.QueryRow(ctx, query, jobID, tenantID)
	job, err := scanJob(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrJobNotFound
		}
		return nil, fmt.Errorf("get generation job by id: %w", err)
	}
	return job, nil
}

func (r *postgresJobRepo) GetJobByIdempotencyKey(ctx context.Context, tenantID, key string) (*domain.GenerationJob, error) {
	query := `SELECT ` + jobColumns + ` FROM generation_jobs WHERE tenant_id = $1 AND idempotency_key = $2`
	row := r.db.QueryRow(ctx, query, tenantID, key)
	job, err := scanJob(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrJobNotFound
		}
		return nil, fmt.Errorf("get generation job by idempotency key: %w", err)
	}
	return job, nil
}

func (r *postgresJobRepo) ListJobs(ctx context.Context, filter domain.ListJobsFilter) ([]*domain.GenerationJob, error) {
	where := []string{"tenant_id = $1"}
	args := []any{filter.TenantID}
	idx := 2

	if filter.SessionID != "" {
		where = append(where, fmt.Sprintf("session_id = $%d", idx))
		args = append(args, filter.SessionID)
		idx++
	}
	if filter.Status.Valid() {
		where = append(where, fmt.Sprintf("status = $%d", idx))
		args = append(args, string(filter.Status))
		idx++
	}

	limit := filter.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	query := fmt.Sprintf(
		`SELECT %s FROM generation_jobs WHERE %s ORDER BY created_at DESC LIMIT $%d OFFSET $%d`,
		jobColumns, strings.Join(where, " AND "), idx, idx+1,
	)
	args = append(args, limit, offset)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list generation jobs: %w", err)
	}
	defer rows.Close()

	var jobs []*domain.GenerationJob
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("scan generation job: %w", err)
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (r *postgresJobRepo) UpdateJobStatus(
	ctx context.Context,
	tenantID, jobID string,
	status domain.GenerationJobStatus,
	patch domain.JobStatusPatch,
) error {
	setClauses := []string{"status = $1", "updated_at = $2"}
	args := []any{string(status), time.Now().UTC()}
	idx := 3

	if patch.AIJobID != "" {
		setClauses = append(setClauses, fmt.Sprintf("ai_job_id = $%d", idx))
		args = append(args, patch.AIJobID)
		idx++
	}
	if patch.ErrorMessage != "" {
		setClauses = append(setClauses, fmt.Sprintf("error_message = $%d", idx))
		args = append(args, patch.ErrorMessage)
		idx++
	}
	if patch.SubmittedAt != nil {
		setClauses = append(setClauses, fmt.Sprintf("submitted_at = $%d", idx))
		args = append(args, patch.SubmittedAt)
		idx++
	}
	if patch.CompletedAt != nil {
		setClauses = append(setClauses, fmt.Sprintf("completed_at = $%d", idx))
		args = append(args, patch.CompletedAt)
		idx++
	}

	query := fmt.Sprintf(
		`UPDATE generation_jobs SET %s WHERE id = $%d AND tenant_id = $%d`,
		strings.Join(setClauses, ", "), idx, idx+1,
	)
	args = append(args, jobID, tenantID)

	tag, err := r.db.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update job status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrJobNotFound
	}
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Artifact sub-resource
// ──────────────────────────────────────────────────────────────────────────────

func (r *postgresJobRepo) RegisterArtifact(ctx context.Context, artifact *domain.GenerationArtifact) error {
	metaJSON, err := marshalJSON(artifact.Metadata)
	if err != nil {
		return fmt.Errorf("marshal artifact metadata: %w", err)
	}

	query := `
		INSERT INTO generation_artifacts (
			id, tenant_id, job_id, type, storage_key, url, format,
			duration_ms, frame_index, timestamp_ms, checksum_sha256, metadata, created_at
		) VALUES (
			$1,$2,$3,$4,$5,$6,$7,
			$8,$9,$10,$11,$12,$13
		)
		ON CONFLICT (id) DO NOTHING`

	_, err = r.db.Exec(ctx, query,
		artifact.ID,
		artifact.TenantID,
		artifact.JobID,
		string(artifact.Type),
		artifact.StorageKey,
		artifact.URL,
		nullableString(artifact.Format),
		artifact.DurationMS,
		artifact.FrameIndex,
		artifact.TimestampMS,
		nullableString(artifact.ChecksumSHA256),
		metaJSON,
		artifact.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("register artifact: %w", err)
	}
	return nil
}

func (r *postgresJobRepo) ListArtifactsByJob(ctx context.Context, tenantID, jobID string) ([]*domain.GenerationArtifact, error) {
	query := `SELECT ` + artifactColumns + `
		FROM generation_artifacts
		WHERE tenant_id = $1 AND job_id = $2
		ORDER BY created_at ASC`

	rows, err := r.db.Query(ctx, query, tenantID, jobID)
	if err != nil {
		return nil, fmt.Errorf("list artifacts by job: %w", err)
	}
	defer rows.Close()

	var artifacts []*domain.GenerationArtifact
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, fmt.Errorf("scan artifact: %w", err)
		}
		artifacts = append(artifacts, a)
	}
	return artifacts, rows.Err()
}

// ──────────────────────────────────────────────────────────────────────────────
// Scan helpers
// ──────────────────────────────────────────────────────────────────────────────

type scanner interface {
	Scan(dest ...any) error
}

func scanJob(row scanner) (*domain.GenerationJob, error) {
	job := &domain.GenerationJob{}
	var (
		sessionID, aiHostID, scriptID, aiJobID, callbackURL, errorMsg *string
		inputJSON, configJSON, targetsJSON, metaJSON                  []byte
	)

	err := row.Scan(
		&job.ID,
		&job.TenantID,
		&sessionID,
		&aiHostID,
		&scriptID,
		&job.IdempotencyKey,
		&job.Status,
		&aiJobID,
		&callbackURL,
		&inputJSON,
		&configJSON,
		&targetsJSON,
		&errorMsg,
		&job.SubmittedAt,
		&job.CompletedAt,
		&metaJSON,
		&job.CreatedBy,
		&job.CreatedAt,
		&job.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	setNullableString(&job.SessionID, sessionID)
	setNullableString(&job.AIHostID, aiHostID)
	setNullableString(&job.ScriptID, scriptID)
	setNullableString(&job.AIJobID, aiJobID)
	setNullableString(&job.CallbackURL, callbackURL)
	setNullableString(&job.ErrorMessage, errorMsg)

	if err := unmarshalJSON(inputJSON, &job.Input); err != nil {
		return nil, fmt.Errorf("unmarshal input: %w", err)
	}
	if err := unmarshalJSON(configJSON, &job.GenerationConfig); err != nil {
		return nil, fmt.Errorf("unmarshal generation_config: %w", err)
	}
	if targetsJSON != nil {
		if err := unmarshalJSON(targetsJSON, &job.UploadTargets); err != nil {
			return nil, fmt.Errorf("unmarshal upload_targets: %w", err)
		}
	}
	if metaJSON != nil {
		if err := unmarshalJSON(metaJSON, &job.Metadata); err != nil {
			return nil, fmt.Errorf("unmarshal metadata: %w", err)
		}
	}
	return job, nil
}

func scanArtifact(row scanner) (*domain.GenerationArtifact, error) {
	a := &domain.GenerationArtifact{}
	var (
		format, checksum *string
		metaJSON         []byte
	)

	err := row.Scan(
		&a.ID,
		&a.TenantID,
		&a.JobID,
		&a.Type,
		&a.StorageKey,
		&a.URL,
		&format,
		&a.DurationMS,
		&a.FrameIndex,
		&a.TimestampMS,
		&checksum,
		&metaJSON,
		&a.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	setNullableString(&a.Format, format)
	setNullableString(&a.ChecksumSHA256, checksum)
	if metaJSON != nil {
		_ = unmarshalJSON(metaJSON, &a.Metadata)
	}
	return a, nil
}

// ──────────────────────────────────────────────────────────────────────────────
// Utility helpers
// ──────────────────────────────────────────────────────────────────────────────

func marshalJSON(v any) ([]byte, error) {
	if v == nil {
		return []byte("null"), nil
	}
	return json.Marshal(v)
}

func unmarshalJSON(data []byte, dst any) error {
	if len(data) == 0 || string(data) == "null" {
		return nil
	}
	return json.Unmarshal(data, dst)
}

func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func setNullableString(dst *string, src *string) {
	if src != nil {
		*dst = *src
	}
}

func isDuplicateKeyError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "duplicate key") ||
		strings.Contains(err.Error(), "23505")
}
