package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// TransitionWithRuntimeReadiness is TransitionSession plus the
// C-SESSION-PREP-001 readiness gate. The stream row is locked FOR UPDATE and
// the ai-connector-owned runtime row FOR SHARE, so neither the classification
// nor the recorded evidence can change between the check and the commit.
func (r *postgresStreamRepo) TransitionWithRuntimeReadiness(ctx context.Context, tenantID, sessionID string, to domain.StreamStatus, patch domain.StatusPatch, check domain.ReadinessCheck) (*domain.StreamSession, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	session, err := getSessionForUpdate(ctx, tx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	readiness, err := loadRuntimeReadiness(ctx, tx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	evidence, err := check(session.Status, readiness)
	if err != nil {
		return nil, err
	}
	if len(evidence) > 0 {
		metadata := maps.Clone(patch.Metadata)
		if metadata == nil {
			metadata = make(map[string]any, len(evidence))
		}
		maps.Copy(metadata, evidence)
		patch.Metadata = metadata
	}
	updated, err := transitionLocked(ctx, tx, session, to, patch)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	cast, err := r.ListSessionCast(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	updated.Cast = cast
	return updated, nil
}

func loadRuntimeReadiness(ctx context.Context, tx pgx.Tx, tenantID, sessionID string) (domain.RuntimeReadiness, error) {
	var readiness domain.RuntimeReadiness
	if err := tx.QueryRow(ctx, `
		SELECT catalog_preparation_mode, platform
		FROM stream_sessions
		WHERE tenant_id = $1 AND id = $2
	`, tenantID, sessionID).Scan(&readiness.CatalogPreparationMode, &readiness.Platform); err != nil {
		return readiness, fmt.Errorf("load stream catalog preparation mode: %w", err)
	}
	var metadata []byte
	err := tx.QueryRow(ctx, `
		SELECT id::text, status, COALESCE(runtime_session_id, ''), metadata
		FROM ai_runtime_sessions
		WHERE tenant_id = $1 AND stream_session_id = $2
		FOR SHARE
	`, tenantID, sessionID).Scan(&readiness.RuntimeID, &readiness.RuntimeStatus, &readiness.RuntimeSessionID, &metadata)
	if errors.Is(err, pgx.ErrNoRows) {
		return readiness, nil
	}
	if err != nil {
		return readiness, fmt.Errorf("load AI runtime readiness: %w", err)
	}
	if err := json.Unmarshal(metadata, &readiness.RuntimeMetadata); err != nil {
		return readiness, fmt.Errorf("decode AI runtime readiness: %w", err)
	}
	return readiness, nil
}
