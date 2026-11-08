package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// PostgresLiveCreditRepository implements usecase.LiveCreditStore and
// usecase.LiveCreditMediaSource. Every tenant-scoped statement runs in a transaction that has set
// app.current_tenant. The three cross-tenant reads are SECURITY DEFINER functions (migration
// 000049); it only ever SELECTs from ai-connector and stream-service tables.
type PostgresLiveCreditRepository struct{ db *pgxpool.Pool }

func NewPostgresLiveCreditRepository(db *pgxpool.Pool) *PostgresLiveCreditRepository {
	return &PostgresLiveCreditRepository{db: db}
}

var (
	_ usecase.LiveCreditStore       = (*PostgresLiveCreditRepository)(nil)
	_ usecase.LiveCreditMediaSource = (*PostgresLiveCreditRepository)(nil)
)

func (r *PostgresLiveCreditRepository) tenantTx(ctx context.Context, tenantID string, fn func(pgx.Tx) error) error {
	if r == nil || r.db == nil {
		return errors.New("postgres live credit repository is not configured")
	}
	if _, err := uuid.Parse(tenantID); err != nil {
		return fmt.Errorf("%w: tenant_id", usecase.ErrLiveCreditInvalid)
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin live credit transaction: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenantID); err != nil {
		return fmt.Errorf("set live credit tenant context: %w", err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresLiveCreditRepository) InTenantTx(ctx context.Context, tenantID string, fn func(usecase.LiveCreditTx) error) error {
	return r.tenantTx(ctx, tenantID, func(tx pgx.Tx) error { return fn(&liveCreditTx{tx: tx, tenantID: tenantID}) })
}

func (r *PostgresLiveCreditRepository) PendingEvidence(ctx context.Context, limit int) ([]usecase.LiveCreditPendingRow, error) {
	rows, err := r.db.Query(ctx, `SELECT webhook_event_id::text, tenant_id::text, event_id, received_at, raw_payload::text FROM live_credit_pending_evidence_v1($1)`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usecase.LiveCreditPendingRow
	for rows.Next() {
		var row usecase.LiveCreditPendingRow
		var raw string
		if err := rows.Scan(&row.WebhookEventID, &row.TenantID, &row.EventID, &row.ReceivedAt, &raw); err != nil {
			return nil, err
		}
		row.Raw = []byte(raw)
		out = append(out, row)
	}
	return out, rows.Err()
}

// DeferEvidence schedules the next attempt of one pending row (migration 000094).
func (r *PostgresLiveCreditRepository) DeferEvidence(ctx context.Context, webhookEventID string) error {
	_, err := r.db.Exec(ctx, `SELECT live_credit_defer_evidence_v1($1::uuid)`, webhookEventID)
	return err
}

func (r *PostgresLiveCreditRepository) BindRuntime(ctx context.Context, runtimeSessionID string) (*usecase.LiveCreditBinding, error) {
	var b usecase.LiveCreditBinding
	var gen *string
	err := r.db.QueryRow(ctx, `SELECT tenant_id::text, business_session_id, generation FROM live_credit_bind_v1($1)`, runtimeSessionID).Scan(&b.TenantID, &b.BusinessSessionID, &gen)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if gen != nil {
		b.Generation = *gen
	}
	return &b, nil
}

func (r *PostgresLiveCreditRepository) OpenMeters(ctx context.Context, limit int) ([]domain.LiveCreditIdentity, error) {
	rows, err := r.db.Query(ctx, `SELECT tenant_id::text, business_session_id, runtime_session_id, generation FROM live_credit_open_meters_v1($1)`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.LiveCreditIdentity
	for rows.Next() {
		var id domain.LiveCreditIdentity
		if err := rows.Scan(&id.TenantID, &id.BusinessSessionID, &id.RuntimeSessionID, &id.Generation); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RecordIntake decides and stores one webhook row. Under a per-identity advisory lock it applies
// semantic dedup: the same (identity, interval_id, boundary) is one fact whatever its event id; an
// identical repeat is a duplicate, a different one (another time, kind, media id or sequence) is a
// conflict and is never billed. It also opens the identity's meter for an accepted row, so a failed
// settlement is retried by the open-meter sweep.
func (r *PostgresLiveCreditRepository) RecordIntake(ctx context.Context, rec usecase.LiveCreditIntakeRecord, now time.Time) (string, error) {
	status, err := r.recordIntake(ctx, rec, now)
	var pgErr *pgconn.PgError
	if err != nil && errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23")) {
		// The database refuses this row's data (too long, a constraint): it can never be stored, so
		// it must not come back first on every pass. Record it as invalid, with the SQLSTATE.
		return r.recordIntake(ctx, usecase.LiveCreditIntakeRecord{
			WebhookEventID: rec.WebhookEventID, TenantID: rec.TenantID, Status: usecase.IntakeInvalid, Reason: "rejected_by_database_" + pgErr.Code,
		}, now)
	}
	return status, err
}

func (r *PostgresLiveCreditRepository) recordIntake(ctx context.Context, rec usecase.LiveCreditIntakeRecord, now time.Time) (string, error) {
	status := rec.Status
	err := r.tenantTx(ctx, rec.TenantID, func(tx pgx.Tx) error {
		reason := rec.Reason
		p := rec.Parsed
		if p != nil {
			id := p.Identity
			// Global lock order: tenant lock (seed 19) THEN identity lock (seed 18); nothing takes them the other way round. Intake takes
			// the tenant lock so that dirtying a meter (needs_settle) is serialized with the refund clawback's exposure check.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 19))`, rec.TenantID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 18))`, identityLockKey(id)); err != nil {
				return err
			}
			if status == "" {
				var err error
				if status, reason, err = classify(ctx, tx, id, p.Evidence); err != nil {
					return err
				}
			}
		}
		var e domain.LiveCreditEvidence
		var id domain.LiveCreditIdentity
		if p != nil {
			e, id = p.Evidence, p.Identity
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO live_credit_evidence_intake (tenant_id, webhook_event_id, status, status_reason,
    business_session_id, runtime_session_id, generation, kind, interval_kind, interval_id, boundary,
    usage_sequence, occurred_at, health_source, reason_code, media_evidence_id)
VALUES ($1, $2, $3, $4, NULLIF($5,''), NULLIF($6,''), NULLIF($7,''), NULLIF($8,''), NULLIF($9,''), NULLIF($10,''), NULLIF($11,''),
    NULLIF($12::bigint,0), $13, NULLIF($14,''), NULLIF($15,''), NULLIF($16,''))
ON CONFLICT (webhook_event_id) DO NOTHING`,
			rec.TenantID, rec.WebhookEventID, status, reason,
			id.BusinessSessionID, id.RuntimeSessionID, id.Generation, e.Kind, e.IntervalKind, e.IntervalID, e.Boundary,
			e.UsageSequence, nullableTime(e.OccurredAt), e.HealthSource, e.ReasonCode, e.MediaEvidenceID)
		if err != nil {
			return fmt.Errorf("insert intake row: %w", err)
		}
		if tag.RowsAffected() == 0 {
			status = "exists"
			return nil
		}
		if status == usecase.IntakeAccepted {
			// Same transaction as the accept: the meter is dirty until a settlement reads this row, so
			// a crash before settlement cannot lose late evidence for an already finalized meter.
			if _, err = (&liveCreditTx{tx: tx, tenantID: rec.TenantID}).EnsureMeter(ctx, id); err == nil {
				_, err = tx.Exec(ctx, `UPDATE live_credit_session_meters SET needs_settle = true WHERE `+identityWhere, identityArgs(id)...)
			}
		}
		return err
	})
	return status, err
}

func classify(ctx context.Context, tx pgx.Tx, id domain.LiveCreditIdentity, e domain.LiveCreditEvidence) (string, string, error) {
	var kind, media string
	var seq int64
	var occurred time.Time
	err := tx.QueryRow(ctx, `
SELECT kind, usage_sequence, occurred_at, COALESCE(media_evidence_id, '')
  FROM live_credit_evidence_intake
 WHERE tenant_id = $1 AND business_session_id = $2 AND runtime_session_id = $3 AND generation = $4
   AND interval_id = $5 AND boundary = $6 AND status = 'accepted'`,
		id.TenantID, id.BusinessSessionID, id.RuntimeSessionID, id.Generation, e.IntervalID, e.Boundary).
		Scan(&kind, &seq, &occurred, &media)
	switch {
	case err == nil:
		if kind == e.Kind && seq == e.UsageSequence && occurred.Equal(e.OccurredAt) && media == e.MediaEvidenceID {
			return usecase.IntakeDuplicate, "same_fact", nil
		}
		return usecase.IntakeConflict, "different_" + e.Boundary + "_for_interval", nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", "", err
	}
	var taken bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM live_credit_evidence_intake
 WHERE tenant_id = $1 AND business_session_id = $2 AND runtime_session_id = $3 AND generation = $4
   AND usage_sequence = $5 AND status = 'accepted')`,
		id.TenantID, id.BusinessSessionID, id.RuntimeSessionID, id.Generation, e.UsageSequence).Scan(&taken); err != nil {
		return "", "", err
	}
	if taken {
		return usecase.IntakeConflict, "usage_sequence_reused", nil
	}
	return usecase.IntakeAccepted, "", nil
}

func identityLockKey(id domain.LiveCreditIdentity) string {
	return strings.Join([]string{id.TenantID, id.BusinessSessionID, id.RuntimeSessionID, id.Generation}, "\x1f")
}

func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// MediaEvidence reads the 010 read-only projection p0_media_evidence_v1 plus the API-owned
// media/platform unusable intervals. It returns nil when no correlated first broadcast exists.
func (r *PostgresLiveCreditRepository) MediaEvidence(ctx context.Context, id domain.LiveCreditIdentity) (*domain.LiveCreditMedia, error) {
	var out *domain.LiveCreditMedia
	err := r.tenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
		var err error
		out, err = readMedia(ctx, tx, id)
		return err
	})
	return out, err
}

// readMedia reads the projection inside an open tenant transaction (the caller set app.current_tenant
// to id.TenantID).
func readMedia(ctx context.Context, tx pgx.Tx, id domain.LiveCreditIdentity) (*domain.LiveCreditMedia, error) {
	session, err := uuid.Parse(id.BusinessSessionID)
	if err != nil {
		return nil, nil // not a stream session id: no media row can exist for it
	}
	var m domain.LiveCreditMedia
	var mediaOK, platformOK *time.Time
	err = tx.QueryRow(ctx, `
SELECT media_evidence_id, first_broadcast_at, media_last_ok_at, platform_last_ok_at FROM p0_media_evidence_v1
 WHERE tenant_id = $1 AND business_session_id = $2 AND runtime_session_id = $3 AND generation = $4`,
		id.TenantID, session, id.RuntimeSessionID, id.Generation).Scan(&m.MediaEvidenceID, &m.FirstBroadcastAt, &mediaOK, &platformOK)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if mediaOK != nil {
		m.MediaOKAt = []time.Time{*mediaOK} // the latest only; settlement keeps the history
	}
	if platformOK != nil {
		m.PlatformOKAt = []time.Time{*platformOK}
	}
	rows, err := tx.Query(ctx, `
SELECT started_at, ended_at FROM p0_media_health_intervals
 WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 ORDER BY started_at`,
		id.TenantID, session, id.Generation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var iv domain.LiveCreditInterval
		if err := rows.Scan(&iv.Start, &iv.End); err != nil {
			return nil, err
		}
		m.Unusable = append(m.Unusable, iv)
	}
	return &m, rows.Err()
}

func (t *liveCreditTx) MediaEvidence(ctx context.Context, id domain.LiveCreditIdentity) (*domain.LiveCreditMedia, error) {
	if !strings.EqualFold(id.TenantID, t.tenantID) {
		return nil, usecase.ErrLiveCreditInvalid // never read another tenant through this transaction
	}
	return readMedia(ctx, t.tx, id)
}

type liveCreditTx struct {
	now      time.Time
	tx       pgx.Tx
	tenantID string
}

func identityArgs(id domain.LiveCreditIdentity) []any {
	return []any{id.TenantID, id.BusinessSessionID, id.RuntimeSessionID, id.Generation}
}

const identityWhere = `tenant_id = $1 AND business_session_id = $2 AND runtime_session_id = $3 AND generation = $4`

func (t *liveCreditTx) LockTenant(ctx context.Context) error {
	_, err := t.tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 19))`, t.tenantID)
	return err
}

func (t *liveCreditTx) EnsureMeter(ctx context.Context, id domain.LiveCreditIdentity) (usecase.LiveCreditMeter, error) {
	if _, err := t.tx.Exec(ctx, `
INSERT INTO live_credit_session_meters (tenant_id, business_session_id, runtime_session_id, generation)
VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, identityArgs(id)...); err != nil {
		return usecase.LiveCreditMeter{}, err
	}
	m := usecase.LiveCreditMeter{Identity: id}
	err := t.tx.QueryRow(ctx, `
SELECT billed_ms_total, settled_through, stop_state, finalized_at, settled_at, settle_seq FROM live_credit_session_meters
 WHERE `+identityWhere+` FOR UPDATE`, identityArgs(id)...).Scan(&m.BilledMS, &m.SettledThrough, &m.StopState, &m.FinalizedAt, &m.SettledAt, &m.SettleSeq)
	return m, err
}

func (t *liveCreditTx) SaveMeter(ctx context.Context, id domain.LiveCreditIdentity, billedMS int64, settledThrough *time.Time, finalized, bumpSeq bool, now time.Time) error {
	_, err := t.tx.Exec(ctx, `
UPDATE live_credit_session_meters
   SET billed_ms_total = $5, settled_through = $6, needs_settle = false, settled_at = $8::timestamptz,
       settle_seq = settle_seq + CASE WHEN $9::boolean THEN 1 ELSE 0 END,
       finalized_at = CASE WHEN $7::boolean THEN COALESCE(finalized_at, $8::timestamptz) ELSE NULL END
 WHERE `+identityWhere, append(identityArgs(id), billedMS, settledThrough, finalized, now, bumpSeq)...)
	return err
}

func (t *liveCreditTx) SetStopState(ctx context.Context, id domain.LiveCreditIdentity, state string) error {
	_, err := t.tx.Exec(ctx, `UPDATE live_credit_session_meters SET stop_state = $5 WHERE `+identityWhere, append(identityArgs(id), state)...)
	return err
}

func (t *liveCreditTx) OpenTenantMeters(ctx context.Context) ([]usecase.LiveCreditMeter, error) {
	rows, err := t.tx.Query(ctx, `
SELECT tenant_id::text, business_session_id, runtime_session_id, generation, billed_ms_total, settled_through, stop_state, finalized_at
  FROM live_credit_session_meters WHERE tenant_id = $1 AND (finalized_at IS NULL OR needs_settle) ORDER BY business_session_id, generation`, t.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usecase.LiveCreditMeter
	for rows.Next() {
		var m usecase.LiveCreditMeter
		if err := rows.Scan(&m.Identity.TenantID, &m.Identity.BusinessSessionID, &m.Identity.RuntimeSessionID, &m.Identity.Generation,
			&m.BilledMS, &m.SettledThrough, &m.StopState, &m.FinalizedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (t *liveCreditTx) AcceptedEvidence(ctx context.Context, id domain.LiveCreditIdentity) ([]domain.LiveCreditEvidence, error) {
	rows, err := t.tx.Query(ctx, `
SELECT kind, interval_kind, interval_id, boundary, usage_sequence, occurred_at,
       COALESCE(health_source, ''), COALESCE(reason_code, ''), COALESCE(media_evidence_id, '')
  FROM live_credit_evidence_intake WHERE `+identityWhere+` AND status = 'accepted' ORDER BY usage_sequence`, identityArgs(id)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.LiveCreditEvidence
	for rows.Next() {
		var e domain.LiveCreditEvidence
		if err := rows.Scan(&e.Kind, &e.IntervalKind, &e.IntervalID, &e.Boundary, &e.UsageSequence, &e.OccurredAt, &e.HealthSource, &e.ReasonCode, &e.MediaEvidenceID); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (t *liveCreditTx) RecordObservation(ctx context.Context, id domain.LiveCreditIdentity, source string, at time.Time) error {
	_, err := t.tx.Exec(ctx, `
INSERT INTO live_credit_health_observations (tenant_id, business_session_id, runtime_session_id, generation, source, ok_at)
VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, append(identityArgs(id), source, at)...)
	return err
}

func (t *liveCreditTx) Observations(ctx context.Context, id domain.LiveCreditIdentity) ([]time.Time, []time.Time, error) {
	rows, err := t.tx.Query(ctx, `SELECT source, ok_at FROM live_credit_health_observations WHERE `+identityWhere+` ORDER BY ok_at`, identityArgs(id)...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var media, platform []time.Time
	for rows.Next() {
		var source string
		var at time.Time
		if err := rows.Scan(&source, &at); err != nil {
			return nil, nil, err
		}
		if source == "media" {
			media = append(media, at)
		} else {
			platform = append(platform, at)
		}
	}
	return media, platform, rows.Err()
}

// LeaseLimit selects the contiguous chain applicable to the evidenced first broadcast.
// Earlier unused pre-live chains may be skipped. A broadcast before or inside a gap
// remains capped by the earlier chain; delayed evidence cannot bill an unleased gap.
func (t *liveCreditTx) LeaseLimit(ctx context.Context, id domain.LiveCreditIdentity, broadcastStart time.Time) (*time.Time, error) {
	rows, err := t.tx.Query(ctx, `SELECT granted_until, granted_ms FROM live_credit_leases WHERE `+identityWhere+` ORDER BY sequence ASC`, identityArgs(id)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var limit *time.Time
	for rows.Next() {
		var until time.Time
		var grantedMS int64
		if err := rows.Scan(&until, &grantedMS); err != nil {
			return nil, err
		}
		start := until.Add(-time.Duration(grantedMS) * time.Millisecond)
		if limit != nil && start.After(*limit) {
			if broadcastStart.IsZero() || broadcastStart.Before(start) {
				break
			}
			// The first broadcast happened under this later chain, not the unused old one.
			limit = nil
		}
		if limit == nil || until.After(*limit) {
			u := until
			limit = &u
		}
	}
	return limit, rows.Err()
}

// CheckSupervisorTerminalReadable reports whether the service role can SELECT the 019 terminal table.
func (r *PostgresLiveCreditRepository) CheckSupervisorTerminalReadable(ctx context.Context) error {
	var readable bool
	if err := r.db.QueryRow(ctx, `SELECT COALESCE(has_table_privilege(current_user, to_regclass('ai_runtime_terminal_outcomes'), 'SELECT'), false)`).Scan(&readable); err != nil {
		return err
	}
	if !readable {
		return usecase.ErrSupervisorTerminalUnreadable
	}
	return nil
}

// SupervisorTerminal implements usecase.LiveCreditTx (P0-FB-020). It reads the 019 terminal table
// through this tenant transaction (the row level security policy applies). An unreadable table is an
// error, never "no decision".
func (t *liveCreditTx) SupervisorTerminal(ctx context.Context, id domain.LiveCreditIdentity) (usecase.SupervisorTerminalState, error) {
	var readable bool
	if err := t.tx.QueryRow(ctx, `SELECT COALESCE(has_table_privilege(current_user, to_regclass('ai_runtime_terminal_outcomes'), 'SELECT'), false)`).Scan(&readable); err != nil {
		return usecase.SupervisorTerminalState{}, err
	}
	if !readable {
		return usecase.SupervisorTerminalState{}, usecase.ErrSupervisorTerminalUnreadable
	}
	var lastLiveness *time.Time
	var lostClass bool
	var terminalAt time.Time
	err := t.tx.QueryRow(ctx, `
SELECT m.last_liveness_at, t.failure_class IN ('runtime_lost', 'control_lost'), t.terminal_at
  FROM ai_runtime_terminal_outcomes t
  LEFT JOIN live_credit_session_meters m
    ON m.tenant_id = t.tenant_id AND m.business_session_id = $2 AND m.runtime_session_id = $3 AND m.generation = $4
 WHERE t.tenant_id = $1 AND t.stream_session_id::text = $2 AND t.runtime_session_id = $3 AND t.generation = $4
   AND t.source = 'api_supervisor'`, identityArgs(id)...).Scan(&lastLiveness, &lostClass, &terminalAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return usecase.SupervisorTerminalState{}, nil
	}
	if err != nil {
		return usecase.SupervisorTerminalState{}, err
	}
	out := usecase.SupervisorTerminalState{Present: true, Lost: lostClass, TerminalAt: terminalAt.UTC()}
	if lastLiveness != nil {
		at := lastLiveness.UTC()
		out.LastLiveness = &at
	}
	return out, nil
}

// RecordLiveness implements usecase.LiveCreditTx: last_liveness_at only moves forward.
func (t *liveCreditTx) RecordLiveness(ctx context.Context, id domain.LiveCreditIdentity, at time.Time) error {
	_, err := t.tx.Exec(ctx, `
INSERT INTO live_credit_session_meters (tenant_id, business_session_id, runtime_session_id, generation, last_liveness_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, business_session_id, runtime_session_id, generation) DO UPDATE
   SET last_liveness_at = GREATEST(COALESCE(live_credit_session_meters.last_liveness_at, EXCLUDED.last_liveness_at), EXCLUDED.last_liveness_at)`,
		append(identityArgs(id), at)...)
	return err
}

func (t *liveCreditTx) InsertEntry(ctx context.Context, tenantID string, e usecase.LiveCreditEntry) (bool, error) {
	if err := t.ensureLots(ctx); err != nil {
		return false, err
	}
	basis, err := json.Marshal(e.Basis)
	if err != nil {
		return false, err
	}
	var id domain.LiveCreditIdentity
	if e.Identity != nil {
		id = *e.Identity
	}
	tag, err := t.tx.Exec(ctx, `
INSERT INTO live_credit_ledger_entries (tenant_id, business_session_id, runtime_session_id, generation, entry_kind, direction,
    amount_ms, settled_through, basis, reason_code, actor_id, idempotency_key)
VALUES ($1, NULLIF($2,''), NULLIF($3,''), NULLIF($4,''), $5, $6, $7, $8, $9::jsonb, $10, $11, $12)
ON CONFLICT (tenant_id, idempotency_key) DO NOTHING`,
		tenantID, id.BusinessSessionID, id.RuntimeSessionID, id.Generation, e.Kind, e.Direction,
		e.AmountMS, e.SettledThrough, string(basis), e.ReasonCode, e.ActorID, e.IdempotencyKey)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 && e.Kind == "grant" {
		if err := t.addGrantLot(ctx, e); err != nil {
			return false, err
		}
	}
	return tag.RowsAffected() == 1, nil
}

func (t *liveCreditTx) EntryByKey(ctx context.Context, tenantID, key string) (*usecase.LiveCreditEntry, error) {
	var e usecase.LiveCreditEntry
	var basis []byte
	err := t.tx.QueryRow(ctx, `
SELECT entry_kind, direction, amount_ms, reason_code, actor_id, idempotency_key, basis FROM live_credit_ledger_entries
 WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, key).Scan(&e.Kind, &e.Direction, &e.AmountMS, &e.ReasonCode, &e.ActorID, &e.IdempotencyKey, &basis)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(basis) > 0 {
		if err := json.Unmarshal(basis, &e.Basis); err != nil {
			return nil, err
		}
	}
	return &e, nil
}

func (t *liveCreditTx) Balance(ctx context.Context) (int64, int64, error) {
	var credits, debits int64
	err := t.tx.QueryRow(ctx, `
SELECT COALESCE(SUM(amount_ms) FILTER (WHERE direction = 'credit'), 0)::bigint,
       COALESCE(SUM(amount_ms) FILTER (WHERE direction = 'debit'), 0)::bigint
  FROM live_credit_ledger_entries WHERE tenant_id = $1`, t.tenantID).Scan(&credits, &debits)
	if err != nil {
		return 0, 0, err
	}
	balance, err := t.lotBalance(ctx)
	return balance + debits, debits, err
}

func (t *liveCreditTx) ExpireLeases(ctx context.Context, now time.Time) error {
	_, err := t.tx.Exec(ctx, `UPDATE live_credit_leases SET status = 'expired' WHERE tenant_id = $1 AND status = 'active' AND granted_until <= $2`, t.tenantID, now)
	return err
}

const leaseColumns = `lease_id::text, tenant_id::text, business_session_id, runtime_session_id, generation, sequence, request_key, final, granted_ms, granted_until, status`

func scanLease(row pgx.Row) (usecase.LiveCreditLease, error) {
	var l usecase.LiveCreditLease
	err := row.Scan(&l.LeaseID, &l.Identity.TenantID, &l.Identity.BusinessSessionID, &l.Identity.RuntimeSessionID, &l.Identity.Generation,
		&l.Sequence, &l.RequestKey, &l.Final, &l.GrantedMS, &l.GrantedUntil, &l.Status)
	return l, err
}

func (t *liveCreditTx) ActiveLeases(ctx context.Context, now time.Time) ([]usecase.LiveCreditLease, error) {
	rows, err := t.tx.Query(ctx, `SELECT `+leaseColumns+` FROM live_credit_leases WHERE tenant_id = $1 AND status = 'active' AND granted_until > $2`, t.tenantID, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []usecase.LiveCreditLease
	for rows.Next() {
		l, err := scanLease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (t *liveCreditTx) LatestLease(ctx context.Context, id domain.LiveCreditIdentity) (*usecase.LiveCreditLease, error) {
	l, err := scanLease(t.tx.QueryRow(ctx, `SELECT `+leaseColumns+` FROM live_credit_leases WHERE `+identityWhere+` ORDER BY sequence DESC LIMIT 1`, identityArgs(id)...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &l, err
}

func (t *liveCreditTx) LeaseByRequestKey(ctx context.Context, key string) (*usecase.LiveCreditLease, error) {
	l, err := scanLease(t.tx.QueryRow(ctx, `SELECT `+leaseColumns+` FROM live_credit_leases WHERE tenant_id = $1 AND request_key = $2`, t.tenantID, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &l, err
}

func (t *liveCreditTx) InsertLease(ctx context.Context, l usecase.LiveCreditLease) (usecase.LiveCreditLease, error) {
	if _, err := t.tx.Exec(ctx, `UPDATE live_credit_leases SET status = 'superseded' WHERE `+identityWhere+` AND status = 'active'`, identityArgs(l.Identity)...); err != nil {
		return l, err
	}
	return scanLease(t.tx.QueryRow(ctx, `
INSERT INTO live_credit_leases (tenant_id, business_session_id, runtime_session_id, generation, sequence, request_key, final, granted_ms, granted_until)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+leaseColumns,
		l.Identity.TenantID, l.Identity.BusinessSessionID, l.Identity.RuntimeSessionID, l.Identity.Generation, l.Sequence, l.RequestKey, l.Final, l.GrantedMS, l.GrantedUntil))
}

func (t *liveCreditTx) Summary(ctx context.Context) (usecase.LiveCreditSummary, error) {
	var s usecase.LiveCreditSummary
	if err := t.ensureLots(ctx); err != nil {
		return s, err
	}
	if err := t.tx.QueryRow(ctx, `
SELECT COALESCE(SUM(amount_ms) FILTER (WHERE entry_kind = 'grant'), 0)::bigint,
       (COALESCE(SUM(amount_ms) FILTER (WHERE direction = 'debit' AND entry_kind NOT IN ('grant', 'clawback')), 0)
        - COALESCE(SUM(amount_ms) FILTER (WHERE direction = 'credit' AND entry_kind NOT IN ('grant', 'clawback')), 0))::bigint,
       (COALESCE(SUM(amount_ms) FILTER (WHERE direction = 'credit'), 0)
        - COALESCE(SUM(amount_ms) FILTER (WHERE direction = 'debit'), 0))::bigint
  FROM live_credit_ledger_entries WHERE tenant_id = $1`, t.tenantID).Scan(&s.GrantedMS, &s.UsedMS, &s.BalanceMS); err != nil {
		return s, err
	}
	var err error
	if s.BalanceMS, err = t.lotBalance(ctx); err != nil {
		return s, err
	}
	if s.Lots, err = t.readLots(ctx); err != nil {
		return s, err
	}
	now := t.creditNow()
	active := make([]usecase.LiveCreditLot, 0)
	for _, l := range s.Lots {
		if l.RemainingMS > 0 && !l.AvailableAt.After(now) && (l.ExpiresAt == nil || l.ExpiresAt.After(now)) {
			active = append(active, l)
			if l.ExpiresAt != nil && (s.NearestExpiresAt == nil || l.ExpiresAt.Before(*s.NearestExpiresAt)) {
				s.NearestExpiresAt = l.ExpiresAt
			}
		}
	}
	s.Lots = active
	s.BalanceMS = max(s.BalanceMS, 0)
	rows, err := t.tx.Query(ctx, `
SELECT business_session_id, generation, billed_ms_total, settled_through, stop_state, finalized_at IS NOT NULL
  FROM live_credit_session_meters WHERE tenant_id = $1 ORDER BY updated_at DESC LIMIT 20`, t.tenantID)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var m usecase.LiveCreditSessionSummary
		if err := rows.Scan(&m.BusinessSessionID, &m.Generation, &m.BilledMS, &m.SettledThrough, &m.StopState, &m.Finalized); err != nil {
			return s, err
		}
		s.Sessions = append(s.Sessions, m)
	}
	if err := rows.Err(); err != nil {
		return s, err
	}
	rows.Close()
	var adj usecase.LiveCreditAdjustment
	err = t.tx.QueryRow(ctx, `
SELECT reason_code, direction, amount_ms, created_at FROM live_credit_ledger_entries
 WHERE tenant_id = $1 AND entry_kind = 'adjustment' ORDER BY created_at DESC, id DESC LIMIT 1`, t.tenantID).
		Scan(&adj.ReasonCode, &adj.Direction, &adj.AmountMS, &adj.CreatedAt)
	switch {
	case err == nil:
		s.LastAdjustment = &adj
	case !errors.Is(err, pgx.ErrNoRows):
		return s, err
	}
	return s, nil
}

// balanceNoticeThresholdMS is the balance at or below which the owner is told the credit is running low.
const balanceNoticeThresholdMS = int64(10 * 60 * 1000)

// QueueBalanceNotice records, inside the caller's transaction, the email "balance low" (balance above 0 and at
// or below the threshold) or "credit exhausted" (balance 0 or less) for the tenant's active owner. The dedupe key
// carries the template, tenant, UTC day and recipient, so a settlement that runs every minute while the balance
// stays low queues ONE message per day, and "low" and "exhausted" never replace each other. Everything runs in a
// savepoint: any failure (including a login without INSERT on email_outbox) is rolled back to the savepoint and
// returned, and the settlement transaction stays valid. The ledger is only read.
func (t *liveCreditTx) QueueBalanceNotice(ctx context.Context) error {
	sp, err := t.tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w: begin: %v", usecase.ErrBalanceNoticeSavepoint, err)
	}
	if err = (&liveCreditTx{tx: sp, tenantID: t.tenantID, now: t.now}).ensureLots(ctx); err == nil {
		_, err = sp.Exec(ctx, `
WITH b AS (
  SELECT COALESCE(SUM(remaining_ms),0)::bigint AS balance_ms
 FROM live_credit_lots WHERE tenant_id=$1::uuid AND available_at<=CURRENT_TIMESTAMP AND (expires_at IS NULL OR expires_at>CURRENT_TIMESTAMP)),
n AS (
  SELECT balance_ms, CASE WHEN balance_ms <= 0 THEN 'credit_exhausted' ELSE 'balance_low' END AS template
    FROM b WHERE balance_ms <= $2::bigint)
INSERT INTO email_outbox (tenant_id, recipient_user_id, to_email, template, payload, dedupe_key)
SELECT $1::uuid, u.id, u.email, n.template,
       jsonb_build_object('balance_ms', GREATEST(n.balance_ms, 0), 'threshold_ms', $2::bigint),
       n.template || ':' || $1::text || ':' || to_char(now() AT TIME ZONE 'UTC', 'YYYYMMDD') || ':' || u.id::text
  FROM n
  JOIN tenant_members tm ON tm.tenant_id = $1::uuid AND tm.role = 'owner'
  JOIN users u ON u.id = tm.user_id AND u.is_active AND btrim(u.email) <> ''
   AND char_length(u.email) <= 254  -- email_outbox.to_email is VARCHAR(254), users.email VARCHAR(255)
ON CONFLICT (dedupe_key) DO NOTHING`, t.tenantID, balanceNoticeThresholdMS)
	}
	if err != nil {
		// Roll back with a context that survives the caller's cancellation: if the savepoint rollback were
		// not actually sent, the outer settlement transaction would stay in the aborted state.
		rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if rbErr := sp.Rollback(rbCtx); rbErr != nil {
			return fmt.Errorf("%w: rollback: %v", usecase.ErrBalanceNoticeSavepoint, rbErr)
		}
		return err // rolled back cleanly: the settlement transaction is intact
	}
	if err := sp.Commit(ctx); err != nil {
		return fmt.Errorf("%w: release: %v", usecase.ErrBalanceNoticeSavepoint, err)
	}
	return nil
}
