package repository

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
)

type postgresAIHostRepo struct {
	db *pgxpool.Pool
}

func NewPostgresAIHostRepository(db *pgxpool.Pool) domain.AIHostRepository {
	return &postgresAIHostRepo{db: db}
}

func (r *postgresAIHostRepo) CreateAIHost(ctx context.Context, host *domain.AIHost) error {
	query := `
		INSERT INTO ai_hosts (id, tenant_id, name, description, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6)`

	_, err := r.db.Exec(ctx, query,
		host.ID, host.TenantID, host.Name, host.Description, host.CreatedAt, host.UpdatedAt)
	return err
}

func (r *postgresAIHostRepo) GetAIHostByID(ctx context.Context, id string) (*domain.AIHost, error) {
	query := `
		SELECT id, tenant_id, name, description, created_at, updated_at
		FROM ai_hosts WHERE id = $1`

	h := &domain.AIHost{}
	err := r.db.QueryRow(ctx, query, id).Scan(
		&h.ID, &h.TenantID, &h.Name, &h.Description, &h.CreatedAt, &h.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errors.New("ai host not found")
		}
		return nil, err
	}
	return h, nil
}

func (r *postgresAIHostRepo) GetAIHostsByTenant(ctx context.Context, tenantID string) ([]*domain.AIHost, error) {
	query := `
		SELECT id, tenant_id, name, description, created_at, updated_at
		FROM ai_hosts WHERE tenant_id = $1 ORDER BY created_at DESC`

	rows, err := r.db.Query(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hosts []*domain.AIHost
	for rows.Next() {
		h := &domain.AIHost{}
		if err := rows.Scan(&h.ID, &h.TenantID, &h.Name, &h.Description, &h.CreatedAt, &h.UpdatedAt); err != nil {
			return nil, err
		}
		hosts = append(hosts, h)
	}
	return hosts, nil
}

func (r *postgresAIHostRepo) UpdateAIHost(ctx context.Context, host *domain.AIHost) error {
	query := `
		UPDATE ai_hosts
		SET name = $1, description = $2, updated_at = $3
		WHERE id = $4`
	_, err := r.db.Exec(ctx, query, host.Name, host.Description, host.UpdatedAt, host.ID)
	return err
}

func (r *postgresAIHostRepo) DeleteAIHost(ctx context.Context, id string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `DELETE FROM ai_host_configs WHERE ai_host_id = $1`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM ai_hosts WHERE id = $1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Configs

func (r *postgresAIHostRepo) CreateConfig(ctx context.Context, config *domain.AIHostConfig) error {
	// Calculate the next version within a transaction
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var currentMaxVersion int
	// Lock the parent host row to prevent TOCTOU when calculating max version
	if _, err := tx.Exec(ctx, "SELECT 1 FROM ai_hosts WHERE id = $1 FOR UPDATE", config.AIHostID); err != nil {
		return err
	}

	err = tx.QueryRow(ctx, "SELECT COALESCE(MAX(version), 0) FROM ai_host_configs WHERE ai_host_id = $1", config.AIHostID).Scan(&currentMaxVersion)
	if err != nil {
		return err
	}

	config.Version = currentMaxVersion + 1

	query := `
		INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status, media_profile, prompt_config, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`

	mediaProfileJSON, err := json.Marshal(config.MediaProfile)
	if err != nil {
		return err
	}
	promptConfigJSON, err := json.Marshal(config.PromptConfig)
	if err != nil {
		return err
	}

	_, err = tx.Exec(ctx, query,
		config.ID, config.AIHostID, config.TenantID, config.Version, config.Status,
		mediaProfileJSON, promptConfigJSON, config.CreatedBy, config.CreatedAt, config.UpdatedAt)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (r *postgresAIHostRepo) GetConfigByID(ctx context.Context, id string) (*domain.AIHostConfig, error) {
	query := `
		SELECT id, ai_host_id, tenant_id, version, status, media_profile, prompt_config, created_by, created_at, updated_at
		FROM ai_host_configs WHERE id = $1`

	return r.scanConfig(ctx, r.db.QueryRow(ctx, query, id))
}

func (r *postgresAIHostRepo) GetConfigsByHostID(ctx context.Context, hostID string) ([]*domain.AIHostConfig, error) {
	query := `
		SELECT id, ai_host_id, tenant_id, version, status, media_profile, prompt_config, created_by, created_at, updated_at
		FROM ai_host_configs WHERE ai_host_id = $1 ORDER BY version DESC`

	rows, err := r.db.Query(ctx, query, hostID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var configs []*domain.AIHostConfig
	for rows.Next() {
		c, err := r.scanConfigFromRows(rows)
		if err != nil {
			return nil, err
		}
		configs = append(configs, c)
	}
	return configs, nil
}

func (r *postgresAIHostRepo) GetActiveConfig(ctx context.Context, hostID string) (*domain.AIHostConfig, error) {
	query := `
		SELECT id, ai_host_id, tenant_id, version, status, media_profile, prompt_config, created_by, created_at, updated_at
		FROM ai_host_configs WHERE ai_host_id = $1 AND status = 'active' LIMIT 1`

	return r.scanConfig(ctx, r.db.QueryRow(ctx, query, hostID))
}

func (r *postgresAIHostRepo) UpdateConfigStatus(ctx context.Context, id string, newStatus string) error {
	query := `UPDATE ai_host_configs SET status = $1, updated_at = CURRENT_TIMESTAMP WHERE id = $2`
	_, err := r.db.Exec(ctx, query, newStatus, id)
	return err
}

func (r *postgresAIHostRepo) ArchiveActiveConfig(ctx context.Context, hostID string) error {
	query := `UPDATE ai_host_configs SET status = 'archived', updated_at = CURRENT_TIMESTAMP WHERE ai_host_id = $1 AND status = 'active'`
	_, err := r.db.Exec(ctx, query, hostID)
	return err
}

func (r *postgresAIHostRepo) ActivateConfigTransaction(ctx context.Context, hostID, configID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	queryArchive := `UPDATE ai_host_configs SET status = 'archived', updated_at = CURRENT_TIMESTAMP WHERE ai_host_id = $1 AND status = 'active'`
	if _, err := tx.Exec(ctx, queryArchive, hostID); err != nil {
		return err
	}

	queryActivate := `UPDATE ai_host_configs SET status = 'active', updated_at = CURRENT_TIMESTAMP WHERE id = $1`
	if _, err := tx.Exec(ctx, queryActivate, configID); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// Helper methods

func (r *postgresAIHostRepo) scanConfig(ctx context.Context, row pgx.Row) (*domain.AIHostConfig, error) {
	c := &domain.AIHostConfig{}
	var mediaProfileJSON, promptConfigJSON []byte

	err := row.Scan(
		&c.ID, &c.AIHostID, &c.TenantID, &c.Version, &c.Status,
		&mediaProfileJSON, &promptConfigJSON, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errors.New("ai host config not found")
		}
		return nil, err
	}

	if len(mediaProfileJSON) > 0 {
		if err := json.Unmarshal(mediaProfileJSON, &c.MediaProfile); err != nil {
			return nil, err
		}
	}
	if len(promptConfigJSON) > 0 {
		if err := json.Unmarshal(promptConfigJSON, &c.PromptConfig); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (r *postgresAIHostRepo) scanConfigFromRows(rows pgx.Rows) (*domain.AIHostConfig, error) {
	c := &domain.AIHostConfig{}
	var mediaProfileJSON, promptConfigJSON []byte

	err := rows.Scan(
		&c.ID, &c.AIHostID, &c.TenantID, &c.Version, &c.Status,
		&mediaProfileJSON, &promptConfigJSON, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	if len(mediaProfileJSON) > 0 {
		if err := json.Unmarshal(mediaProfileJSON, &c.MediaProfile); err != nil {
			return nil, err
		}
	}
	if len(promptConfigJSON) > 0 {
		if err := json.Unmarshal(promptConfigJSON, &c.PromptConfig); err != nil {
			return nil, err
		}
	}
	return c, nil
}
