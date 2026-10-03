package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/livento/livento/pkg/safeerr"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// PostgresP0MediaRepository persists the P0-FB-010 D5 tables. stream_sessions
// and ai_runtime_sessions are read-only here.
type PostgresP0MediaRepository struct {
	db *pgxpool.Pool
	// observeIntervals (LIVENTO_FAILURE_SUPERVISOR_ENABLED, P0-FB-020) turns on the observation-time
	// refresh and the atomic reason change of open intervals. Off, OpenMediaInterval is exactly the
	// pre-P0-FB-020 INSERT ... ON CONFLICT DO NOTHING.
	observeIntervals bool
}

// WithIntervalObservations enables the P0-FB-020 interval write path.
func (r *PostgresP0MediaRepository) WithIntervalObservations(on bool) *PostgresP0MediaRepository {
	r.observeIntervals = on
	return r
}

func NewPostgresP0MediaRepository(db *pgxpool.Pool) *PostgresP0MediaRepository {
	return &PostgresP0MediaRepository{db: db}
}

// tenantTx runs fn in a transaction whose app.current_tenant is tenantID, so the FORCEd
// row-level security on the D5 tables (migration 000046) admits exactly that tenant's rows
// for both the owner and a non-owner role.
func (r *PostgresP0MediaRepository) tenantTx(ctx context.Context, tenantID string, fn func(tx pgx.Tx) error) error {
	return r.scopedTx(ctx, tenantID, fn)
}

func (r *PostgresP0MediaRepository) scopedTx(ctx context.Context, tenantID string, fn func(tx pgx.Tx) error) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenantID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

const p0MediaColumnsBase = `id::text, tenant_id::text, stream_session_id::text, runtime_session_id, generation, state,
	COALESCE(binding_id::text, ''), COALESCE(destination_id::text, ''), COALESCE(external_live_id, ''),
	COALESCE(room_name, ''), COALESCE(avatar_identity, ''), COALESCE(source_id, ''), COALESCE(egress_id, ''),
	COALESCE(readiness_id, ''), readiness_recorded_at, publish_requested_at, live_confirmed_at,
	COALESCE(opening_turn_id, ''), COALESCE(media_utterance_id, ''), COALESCE(media_evidence_id, ''), first_broadcast_at,
	cleanup, last_error_class, state_entered_at, created_at, updated_at`

// p0MediaColumns is read without the claim token; only a claim returns it (p0MediaClaimColumns).
const p0MediaColumns = p0MediaColumnsBase + `, ''::text`
const p0MediaClaimColumns = p0MediaColumnsBase + `, claim_token::text`

type rowScanner interface{ Scan(dest ...any) error }

func scanP0Media(row rowScanner) (*domain.P0MediaSession, error) {
	var m domain.P0MediaSession
	var state string
	var cleanup []byte
	if err := row.Scan(&m.ID, &m.TenantID, &m.StreamSessionID, &m.RuntimeSessionID, &m.Generation, &state,
		&m.BindingID, &m.DestinationID, &m.ExternalLiveID, &m.RoomName, &m.AvatarIdentity, &m.SourceID, &m.EgressID,
		&m.ReadinessID, &m.ReadinessRecordedAt, &m.PublishRequestedAt, &m.LiveConfirmedAt,
		&m.OpeningTurnID, &m.MediaUtteranceID, &m.MediaEvidenceID, &m.FirstBroadcastAt,
		&cleanup, &m.LastErrorClass, &m.StateEnteredAt, &m.CreatedAt, &m.UpdatedAt, &m.ClaimToken); err != nil {
		return nil, err
	}
	m.State = domain.MediaState(state)
	if err := json.Unmarshal(cleanup, &m.Cleanup); err != nil {
		return nil, fmt.Errorf("decode p0 media cleanup: %w", err)
	}
	if m.Cleanup.Refs == nil {
		m.Cleanup.Refs = map[string]string{}
	}
	return &m, nil
}

func (r *PostgresP0MediaRepository) IsFacebookP0(ctx context.Context, tenantID, sessionID string) (bool, error) {
	var ok bool
	err := r.tenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT platform = 'facebook' AND catalog_preparation_mode <> 'legacy'
			FROM stream_sessions WHERE tenant_id = $1 AND id = $2`, tenantID, sessionID).Scan(&ok)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, domain.ErrSessionNotFound
	}
	return ok, err
}

func (r *PostgresP0MediaRepository) LoadRuntimeMedia(ctx context.Context, tenantID, sessionID string) (domain.RuntimeMediaInfo, bool, error) {
	var info domain.RuntimeMediaInfo
	var metadata []byte
	err := r.tenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT id::text, status, COALESCE(runtime_session_id, ''), COALESCE(livekit_url, ''), metadata
			FROM ai_runtime_sessions
			WHERE tenant_id = $1 AND stream_session_id = $2`, tenantID, sessionID).
			Scan(&info.RowID, &info.Status, &info.RuntimeSessionID, &info.LiveKitURL, &metadata)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return info, false, nil
	}
	if err != nil {
		return info, false, fmt.Errorf("load AI runtime media info: %w", err)
	}
	if err := json.Unmarshal(metadata, &info.Metadata); err != nil {
		return info, false, fmt.Errorf("decode AI runtime media info: %w", err)
	}
	return info, true, nil
}

// ListMediaWork returns Facebook P0 sessions that need media work: live
// pipeline stages, and terminal sessions whose media row is not cleaned yet.
// It is the one cross-tenant read, served by the SECURITY DEFINER function
// p0_media_work_v1 (migration 000046), which returns only (tenant_id, session_id) and is
// executable only by explicitly granted roles. No session setting is involved.
func (r *PostgresP0MediaRepository) ListMediaWork(ctx context.Context, limit int) ([]domain.MediaWorkItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 25
	}
	rows, err := r.db.Query(ctx, `SELECT tenant_id::text, session_id::text FROM p0_media_work_v1($1)`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []domain.MediaWorkItem
	for rows.Next() {
		var item domain.MediaWorkItem
		if err := rows.Scan(&item.TenantID, &item.SessionID); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r *PostgresP0MediaRepository) ListMediaSessions(ctx context.Context, tenantID, sessionID string) ([]*domain.P0MediaSession, error) {
	var out []*domain.P0MediaSession
	err := r.tenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+p0MediaColumns+` FROM p0_media_sessions
			WHERE tenant_id = $1 AND stream_session_id = $2 ORDER BY created_at, id`, tenantID, sessionID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m, err := scanP0Media(rows)
			if err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

func (r *PostgresP0MediaRepository) ClaimMediaSession(ctx context.Context, id domain.MediaIdentity, now time.Time, lease time.Duration) (*domain.P0MediaSession, bool, error) {
	var row *domain.P0MediaSession
	err := r.tenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO p0_media_sessions (tenant_id, stream_session_id, runtime_session_id, generation)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (tenant_id, stream_session_id, generation) DO NOTHING`,
			id.TenantID, id.StreamSessionID, id.RuntimeSessionID, id.Generation); err != nil {
			return err
		}
		var err error
		row, err = scanP0Media(tx.QueryRow(ctx, `
			UPDATE p0_media_sessions SET lease_until = $5, claim_token = gen_random_uuid()
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3
			  AND (lease_until IS NULL OR lease_until < $4)
			RETURNING `+p0MediaClaimColumns, id.TenantID, id.StreamSessionID, id.Generation, now, now.Add(lease)))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return row, true, nil
}

// Writes that are deliberately NOT claim-fenced, and why that is safe: RecordMediaEvidence (the one
// first-broadcast row; immutable once set by a trigger and by FOR UPDATE + "created once"),
// OpenMediaInterval / CloseMediaInterval (ON CONFLICT DO NOTHING and close-once by trigger and a unique
// open-interval index), MarkMediaObservedOK (GREATEST: it can only move forward). None of them touches
// state, cleanup refs or the lease, and a replay by a stale worker is idempotent or a no-op.
//
// SaveMediaSession persists the row only for the claim that still owns it. The claim token, not the
// lease clock, is the fence: a lease expiring changes nothing by itself (a slow worker nobody has
// replaced may still finish), but the moment another worker claims the row its token replaces ours
// and every later save of ours matches no row. A release clears the token, so a save after a release
// is stale as well. A stale save changes nothing and returns ErrMediaClaimStale.
func (r *PostgresP0MediaRepository) SaveMediaSession(ctx context.Context, m *domain.P0MediaSession, releaseLease bool) error {
	if m.ClaimToken == "" {
		return domain.ErrMediaClaimStale
	}
	m.Cleanup.LastErrorClass = safeerr.Code(m.Cleanup.LastErrorClass)
	cleanup, err := json.Marshal(m.Cleanup)
	if err != nil {
		return err
	}
	return r.tenantTx(ctx, m.TenantID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE p0_media_sessions SET
				state = $4, state_entered_at = $5,
				binding_id = NULLIF($6, '')::uuid, destination_id = NULLIF($7, '')::uuid, external_live_id = NULLIF($8, ''),
				room_name = NULLIF($9, ''), avatar_identity = NULLIF($10, ''), source_id = NULLIF($11, ''), egress_id = NULLIF($12, ''),
				readiness_id = NULLIF($13, ''), readiness_recorded_at = $14, publish_requested_at = $15, live_confirmed_at = $16,
				cleanup = $17, last_error_class = $18,
				lease_until = CASE WHEN $19 THEN NULL ELSE lease_until END,
				claim_token = CASE WHEN $19 THEN NULL ELSE claim_token END
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3
			  AND claim_token = $20::uuid`,
			m.TenantID, m.StreamSessionID, m.Generation, string(m.State), m.StateEnteredAt,
			m.BindingID, m.DestinationID, m.ExternalLiveID, m.RoomName, m.AvatarIdentity, m.SourceID, m.EgressID,
			m.ReadinessID, m.ReadinessRecordedAt, m.PublishRequestedAt, m.LiveConfirmedAt,
			cleanup, safeerr.Code(m.LastErrorClass), releaseLease, m.ClaimToken)
		if err != nil || tag.RowsAffected() == 1 {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT true FROM p0_media_sessions
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3`, m.TenantID, m.StreamSessionID, m.Generation).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrMediaSessionNotFound
			}
			return err
		}
		return domain.ErrMediaClaimStale
	})
}

func (r *PostgresP0MediaRepository) RecordMediaEvidence(ctx context.Context, id domain.MediaIdentity, evidenceID, openingTurnID, utteranceID string, firstBroadcastAt time.Time) (*domain.P0MediaSession, bool, error) {
	var row *domain.P0MediaSession
	created := false
	err := r.tenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
		current, err := scanP0Media(tx.QueryRow(ctx, `SELECT `+p0MediaColumns+` FROM p0_media_sessions
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 FOR UPDATE`, id.TenantID, id.StreamSessionID, id.Generation))
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrMediaSessionNotFound
		}
		if err != nil {
			return err
		}
		if current.MediaEvidenceID != "" {
			row = current
			return nil
		}
		row, err = scanP0Media(tx.QueryRow(ctx, `
			UPDATE p0_media_sessions SET media_evidence_id = $4, opening_turn_id = $5, media_utterance_id = $6, first_broadcast_at = $7
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3
			RETURNING `+p0MediaColumns, id.TenantID, id.StreamSessionID, id.Generation, evidenceID, openingTurnID, utteranceID, firstBroadcastAt))
		created = err == nil
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return row, created, nil
}

func (r *PostgresP0MediaRepository) OpenMediaInterval(ctx context.Context, id domain.MediaIdentity, source, reason string, at, observedAt time.Time) error {
	if !r.observeIntervals {
		return r.tenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
				INSERT INTO p0_media_health_intervals (tenant_id, stream_session_id, generation, source, reason, started_at)
				VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT DO NOTHING`, id.TenantID, id.StreamSessionID, id.Generation, source, reason, at)
			return err
		})
	}
	var observed *time.Time
	if !observedAt.IsZero() {
		observed = &observedAt
	}
	return r.tenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
		// A new reason for the same source: close the old interval (history is preserved) and open the
		// new one in this same transaction, so a changing fault never leaves a stale interval behind.
		if _, err := tx.Exec(ctx, `
			UPDATE p0_media_health_intervals SET ended_at = GREATEST($5, started_at)
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 AND source = $4
			  AND ended_at IS NULL AND reason <> $6`, id.TenantID, id.StreamSessionID, id.Generation, source, at, reason); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO p0_media_health_intervals (tenant_id, stream_session_id, generation, source, reason, started_at, last_observed_at)
			VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7::timestamptz, $6))
			ON CONFLICT (tenant_id, stream_session_id, generation, source) WHERE ended_at IS NULL DO UPDATE
			   SET last_observed_at = GREATEST(p0_media_health_intervals.last_observed_at, $7::timestamptz)
			 WHERE p0_media_health_intervals.reason = EXCLUDED.reason`,
			id.TenantID, id.StreamSessionID, id.Generation, source, reason, at, observed)
		return err
	})
}

func (r *PostgresP0MediaRepository) CloseMediaInterval(ctx context.Context, id domain.MediaIdentity, source string, at time.Time) error {
	return r.tenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE p0_media_health_intervals SET ended_at = GREATEST($5, started_at)
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 AND source = $4 AND ended_at IS NULL`,
			id.TenantID, id.StreamSessionID, id.Generation, source, at)
		return err
	})
}

func (r *PostgresP0MediaRepository) MarkMediaObservedOK(ctx context.Context, id domain.MediaIdentity, source string, at time.Time) error {
	column := "media_last_ok_at"
	switch source {
	case domain.MediaSourceMedia:
	case domain.MediaSourcePlatform:
		column = "platform_last_ok_at"
	default:
		return fmt.Errorf("unknown media source %q", source)
	}
	return r.tenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE p0_media_sessions SET `+column+` = GREATEST(COALESCE(`+column+`, $4), $4)
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3`,
			id.TenantID, id.StreamSessionID, id.Generation, at)
		return err
	})
}

func (r *PostgresP0MediaRepository) ListMediaIntervals(ctx context.Context, id domain.MediaIdentity) ([]domain.MediaInterval, error) {
	var out []domain.MediaInterval
	err := r.tenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT source, reason, started_at, ended_at, last_observed_at FROM p0_media_health_intervals
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 ORDER BY started_at, source`,
			id.TenantID, id.StreamSessionID, id.Generation)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var interval domain.MediaInterval
			if err := rows.Scan(&interval.Source, &interval.Reason, &interval.StartedAt, &interval.EndedAt, &interval.LastObservedAt); err != nil {
				return err
			}
			out = append(out, interval)
		}
		return rows.Err()
	})
	return out, err
}

// MediaLastObserved implements domain.P0MediaRepository (P0-FB-020): read-only.
func (r *PostgresP0MediaRepository) MediaLastObserved(ctx context.Context, id domain.MediaIdentity) (media, platform *time.Time, err error) {
	err = r.tenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT media_last_ok_at, platform_last_ok_at FROM p0_media_sessions
			WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3`,
			id.TenantID, id.StreamSessionID, id.Generation).Scan(&media, &platform)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, domain.ErrMediaSessionNotFound
	}
	return media, platform, err
}

func (r *PostgresP0MediaRepository) GetMediaEvidence(ctx context.Context, tenantID, mediaEvidenceID string) (*domain.MediaEvidence, error) {
	var evidence domain.MediaEvidence
	err := r.tenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT media_evidence_id, tenant_id::text, business_session_id::text, runtime_session_id, generation,
			       first_broadcast_at, COALESCE(destination_id::text, ''), COALESCE(egress_id, ''),
			       media_last_ok_at, platform_last_ok_at
			FROM p0_media_evidence_v1 WHERE tenant_id = $1 AND media_evidence_id = $2`, tenantID, strings.TrimSpace(mediaEvidenceID)).
			Scan(&evidence.MediaEvidenceID, &evidence.Identity.TenantID, &evidence.Identity.StreamSessionID,
				&evidence.Identity.RuntimeSessionID, &evidence.Identity.Generation,
				&evidence.FirstBroadcastAt, &evidence.DestinationID, &evidence.EgressID,
				&evidence.MediaLastOKAt, &evidence.PlatformLastOKAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrMediaSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	evidence.Unusable, err = r.ListMediaIntervals(ctx, evidence.Identity)
	return &evidence, err
}
