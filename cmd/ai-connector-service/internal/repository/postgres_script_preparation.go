package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// Same four keys the pre-000117 code kept in ai_runtime_sessions.metadata.
var legacyScriptPreparationKeys = []string{
	"merchant_preparation", "merchant_generation", "merchant_generation_budget", "merchant_part_generation_budget",
}

// GetScriptPreparation implements domain.ScriptPreparationStore.
func (r *postgresAIRuntimeControlRepository) GetScriptPreparation(ctx context.Context, tenantID, streamSessionID string) (map[string]any, bool, error) {
	var raw []byte
	err := r.db.QueryRow(ctx, `
		SELECT state FROM session_script_preparation
		WHERE tenant_id = $1 AND session_id = $2`, tenantID, streamSessionID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get script preparation: %w", err)
	}
	var state map[string]any
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, false, fmt.Errorf("decode script preparation: %w", err)
	}
	return state, true, nil
}

// MergeScriptPreparation implements domain.ScriptPreparationStore.
func (r *postgresAIRuntimeControlRepository) MergeScriptPreparation(ctx context.Context, tenantID, streamSessionID string, patch map[string]any) error {
	state, err := json.Marshal(emptyMapIfNil(patch))
	if err != nil {
		return fmt.Errorf("marshal script preparation patch: %w", err)
	}
	_, err = r.db.Exec(ctx, `
		INSERT INTO session_script_preparation (tenant_id, session_id, state)
		VALUES ($1, $2, $3::jsonb)
		ON CONFLICT (tenant_id, session_id)
		DO UPDATE SET state = session_script_preparation.state || EXCLUDED.state`,
		tenantID, streamSessionID, state)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return domain.ErrAIRuntimeSessionNotFound
	}
	if err != nil {
		return fmt.Errorf("merge script preparation: %w", err)
	}
	return nil
}

// AdoptLegacyScriptPreparation implements domain.ScriptPreparationStore.
func (r *postgresAIRuntimeControlRepository) AdoptLegacyScriptPreparation(ctx context.Context, tenantID, streamSessionID string) (bool, error) {
	tag, err := r.db.Exec(ctx, `
		INSERT INTO session_script_preparation (tenant_id, session_id, state)
		SELECT tenant_id, stream_session_id,
		       (SELECT jsonb_object_agg(e.key, e.value) FROM jsonb_each(metadata) e WHERE e.key = ANY($3::text[]))
		FROM ai_runtime_sessions
		WHERE tenant_id = $1 AND stream_session_id = $2 AND metadata ?| $3::text[]
		ON CONFLICT (tenant_id, session_id) DO NOTHING`,
		tenantID, streamSessionID, legacyScriptPreparationKeys)
	if err != nil {
		return false, fmt.Errorf("adopt legacy script preparation: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
