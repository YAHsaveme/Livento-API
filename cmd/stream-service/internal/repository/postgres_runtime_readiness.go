package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	readiness, err := loadRuntimeReadiness(ctx, tx, tenantID, sessionID, true)
	if err != nil {
		return nil, err
	}
	if err := loadFacebookReadiness(ctx, tx, session, &readiness, bindingGated(to)); err != nil {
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

func loadRuntimeReadiness(ctx context.Context, tx pgx.Tx, tenantID, sessionID string, locked bool) (domain.RuntimeReadiness, error) {
	var readiness domain.RuntimeReadiness
	if err := tx.QueryRow(ctx, `
		SELECT catalog_preparation_mode, platform
		FROM stream_sessions
		WHERE tenant_id = $1 AND id = $2
	`, tenantID, sessionID).Scan(&readiness.CatalogPreparationMode, &readiness.Platform); err != nil {
		return readiness, fmt.Errorf("load stream catalog preparation mode: %w", err)
	}
	var metadata []byte
	query := `
		SELECT id::text, status, COALESCE(runtime_session_id, ''), metadata
		FROM ai_runtime_sessions
		WHERE tenant_id = $1 AND stream_session_id = $2
	`
	if locked {
		query += " FOR SHARE"
	}
	err := tx.QueryRow(ctx, query, tenantID, sessionID).Scan(&readiness.RuntimeID, &readiness.RuntimeStatus, &readiness.RuntimeSessionID, &metadata)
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

// bindingGated reports the targets whose checks depend on the Live binding.
// Any other transition (failure, ending, cleanup) reads it without a lock, so
// a 009 writer can neither delay it nor fail it as BUSY.
func bindingGated(to domain.StreamStatus) bool {
	return to == domain.StatusPreparing || to == domain.StatusReady || to == domain.StatusLive
}

func loadFacebookReadiness(ctx context.Context, tx pgx.Tx, session *domain.StreamSession, readiness *domain.RuntimeReadiness, locked bool) error {
	readiness.Platform = session.Platform
	readiness.ExternalSessionID = session.ExternalSessionID
	readiness.ActualStartAt = session.ActualStartAt
	readiness.PlatformConnectionID = session.PlatformConnectionID
	readiness.PlatformAccountID = session.PlatformAccountID
	if session.Platform != domain.PlatformFacebook {
		return nil
	}
	// 009 completes in binding -> stream order. Never wait on its binding
	// while holding the stream row: let completion win and ask start to retry.
	lock := ""
	if locked {
		lock = " FOR SHARE NOWAIT"
	}
	err := tx.QueryRow(ctx, `SELECT state, COALESCE(external_session_id, ''), platform_connection_id::text, page_id
		FROM facebook_live_bindings WHERE tenant_id = $1 AND session_id = $2`+lock,
		session.TenantID, session.ID).Scan(&readiness.LiveBindingState, &readiness.LiveBindingExternalID,
		&readiness.LiveBindingConnectionID, &readiness.LiveBindingPageID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return facebookReadinessError(err)
	}
	err = tx.QueryRow(ctx, `SELECT status = 'active' AND platform = 'facebook'
		AND external_account_id = $3 AND (token_expires_at IS NULL OR token_expires_at > CURRENT_TIMESTAMP)
		FROM platform_connections WHERE tenant_id = $1 AND id = $2`+lock,
		session.TenantID, session.PlatformConnectionID, session.PlatformAccountID).Scan(&readiness.PlatformConnectionUsable)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return facebookReadinessError(err)
}

func facebookReadinessError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" {
		return domain.ErrFacebookLiveBindingBusy
	}
	return err
}

// A single repeatable-read snapshot prevents mixing a past stream state with
// a newer generation or binding. This view never takes lifecycle row locks.
func (r *postgresStreamRepo) GetSessionReadiness(ctx context.Context, tenantID, sessionID string) (*domain.StreamSession, domain.RuntimeReadiness, error) {
	var readiness domain.RuntimeReadiness
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, readiness, err
	}
	defer tx.Rollback(ctx)
	session, err := scanSession(tx.QueryRow(ctx, "SELECT "+sessionColumns+" FROM stream_sessions WHERE tenant_id = $1 AND id = $2", tenantID, sessionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, readiness, domain.ErrSessionNotFound
	}
	if err != nil {
		return nil, readiness, err
	}
	readiness, err = loadRuntimeReadiness(ctx, tx, tenantID, sessionID, false)
	if err != nil {
		return nil, readiness, err
	}
	if err := loadFacebookReadiness(ctx, tx, session, &readiness, false); err != nil {
		return nil, readiness, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, readiness, err
	}
	return session, readiness, nil
}
