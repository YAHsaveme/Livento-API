package repository

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-019 durable terminal outcomes. Every statement runs in one transaction
// that sets app.current_tenant from the authenticated callback identity, so the
// forced row level security applies even to the table owner. A transaction
// never calls back into the pool: the only connection held is tx.

const terminalColumns = `
	tenant_id, stream_session_id, generation, runtime_session_id, terminal_record_id, record_hash,
	terminal_phase, reason_code, failure_class, business_outcome, source, command_id, actor_id,
	terminal_sequence, first_ai_broadcast, first_playable_evidence_id,
	stop_requested_at, closing_started_at, ending_started_at, terminal_at, recorded_at, reconciled_at,
	cleanup_status, cleanup_attempts, cleanup_last_error_class, cleanup_refs, evidence_refs, received_at`

type postgresTerminalOutcomeRepository struct {
	db *pgxpool.Pool
}

func NewPostgresTerminalOutcomeRepository(db *pgxpool.Pool) domain.TerminalOutcomeRepository {
	return &postgresTerminalOutcomeRepository{db: db}
}

func (r *postgresTerminalOutcomeRepository) inTenantTx(ctx context.Context, tenantID string, fn func(pgx.Tx) error) error {
	if _, err := uuid.Parse(tenantID); err != nil {
		return fmt.Errorf("%w: tenant_id must be a UUID", executioncontract.ErrInvalidTerminalRecord)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenantID); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC().Truncate(time.Microsecond)
	return &u
}

func scanTerminal(row pgx.Row) (*domain.StoredTerminal, error) {
	var (
		s                                                     domain.StoredTerminal
		phase, reason, outcome, source, cleanupStatus         string
		failure, commandID, actorID, playable, cleanupLastErr *string
		sequence                                              int64
		cleanupRefs, evidenceRefs                             []byte
		stop, closing, ending, reconciled                     *time.Time
		terminalAt, recordedAt, receivedAt                    time.Time
	)
	if err := row.Scan(
		&s.Identity.TenantID, &s.Identity.BusinessSessionID, &s.Identity.Generation, &s.Identity.RuntimeSessionID,
		&s.TerminalRecordID, &s.RecordHash, &phase, &reason, &failure, &outcome, &source, &commandID, &actorID,
		&sequence, &s.FirstAIBroadcast, &playable, &stop, &closing, &ending, &terminalAt, &recordedAt, &reconciled,
		&cleanupStatus, &s.Cleanup.Attempts, &cleanupLastErr, &cleanupRefs, &evidenceRefs, &receivedAt,
	); err != nil {
		return nil, err
	}
	s.TerminalPhase, s.ReasonCode = executioncontract.Phase(phase), executioncontract.ReasonCode(reason)
	s.BusinessOutcome, s.Source = executioncontract.BusinessOutcome(outcome), executioncontract.TerminalSource(source)
	if failure != nil {
		fc := executioncontract.FailureClass(*failure)
		s.FailureClass = &fc
	}
	if commandID != nil && actorID != nil {
		s.CommandRef = &executioncontract.CommandRef{CommandID: *commandID, ActorID: *actorID}
	}
	s.TerminalSequence, s.FirstPlayableEvidenceID = uint64(sequence), playable
	s.StopRequestedAt, s.ClosingStartedAt, s.EndingStartedAt = utcPtr(stop), utcPtr(closing), utcPtr(ending)
	s.TerminalAt, s.RecordedAt, s.ReceivedAt = terminalAt.UTC(), recordedAt.UTC(), receivedAt.UTC()
	s.ReconciledAt = utcPtr(reconciled)
	s.Cleanup.Status, s.Cleanup.LastErrorClass = executioncontract.CleanupStatus(cleanupStatus), cleanupLastErr
	if err := json.Unmarshal(cleanupRefs, &s.Cleanup.Refs); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(evidenceRefs, &s.EvidenceRefs); err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *postgresTerminalOutcomeRepository) GetTerminal(ctx context.Context, tenantID, streamSessionID, generation string) (*domain.StoredTerminal, error) {
	var out *domain.StoredTerminal
	err := r.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		out, err = selectTerminal(ctx, tx, tenantID, streamSessionID, &generation, false)
		return err
	})
	return out, err
}

func (r *postgresTerminalOutcomeRepository) LatestTerminal(ctx context.Context, tenantID, streamSessionID string) (*domain.StoredTerminal, error) {
	var out *domain.StoredTerminal
	err := r.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		out, err = selectTerminal(ctx, tx, tenantID, streamSessionID, nil, false)
		return err
	})
	return out, err
}

// selectTerminal returns domain.ErrTerminalNotFound when no row is visible.
func selectTerminal(ctx context.Context, tx pgx.Tx, tenantID, sessionID string, generation *string, lock bool) (*domain.StoredTerminal, error) {
	if _, err := uuid.Parse(sessionID); err != nil {
		return nil, fmt.Errorf("%w: business_session_id must be a UUID", executioncontract.ErrInvalidTerminalRecord)
	}
	query := `SELECT ` + terminalColumns + ` FROM ai_runtime_terminal_outcomes WHERE tenant_id = $1 AND stream_session_id = $2`
	args := []any{tenantID, sessionID}
	if generation != nil {
		query += ` AND generation = $3`
		args = append(args, *generation)
	}
	query += ` ORDER BY received_at DESC, id LIMIT 1`
	if lock {
		query += ` FOR UPDATE`
	}
	stored, err := scanTerminal(tx.QueryRow(ctx, query, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrTerminalNotFound
	}
	return stored, err
}

func insertEvent(ctx context.Context, tx pgx.Tx, rec executioncontract.TerminalRecord, kind, dedupe string) error {
	payload, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO ai_runtime_terminal_events
			(tenant_id, stream_session_id, generation, terminal_record_id, kind, dedupe_key, incoming_record_hash, payload)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)
		ON CONFLICT (tenant_id, stream_session_id, generation, kind, dedupe_key) DO NOTHING`,
		rec.Identity.TenantID, rec.Identity.BusinessSessionID, rec.Identity.Generation, rec.TerminalRecordID,
		kind, dedupe, rec.RecordHash, string(payload))
	return err
}

func updateMutable(ctx context.Context, tx pgx.Tx, id executioncontract.Identity, cleanup executioncontract.Cleanup, refs executioncontract.EvidenceRefs) error {
	cleanupRefs, err := json.Marshal(cleanup.Refs)
	if err != nil {
		return err
	}
	evidence, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE ai_runtime_terminal_outcomes
		   SET cleanup_status = $4, cleanup_attempts = $5, cleanup_last_error_class = $6,
		       cleanup_refs = $7::jsonb, evidence_refs = $8::jsonb
		 WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3`,
		id.TenantID, id.BusinessSessionID, id.Generation, string(cleanup.Status), cleanup.Attempts,
		cleanup.LastErrorClass, string(cleanupRefs), string(evidence))
	return err
}

func insertTerminal(ctx context.Context, tx pgx.Tx, rec executioncontract.TerminalRecord) (bool, error) {
	cleanupRefs, err := json.Marshal(rec.Cleanup.Refs)
	if err != nil {
		return false, err
	}
	evidence, err := json.Marshal(rec.EvidenceRefs)
	if err != nil {
		return false, err
	}
	var commandID, actorID *string
	if rec.CommandRef != nil {
		commandID, actorID = &rec.CommandRef.CommandID, &rec.CommandRef.ActorID
	}
	var failure *string
	if rec.FailureClass != nil {
		f := string(*rec.FailureClass)
		failure = &f
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO ai_runtime_terminal_outcomes (
			tenant_id, stream_session_id, generation, runtime_session_id, terminal_record_id, record_hash,
			terminal_phase, reason_code, failure_class, business_outcome, source, command_id, actor_id,
			terminal_sequence, first_ai_broadcast, first_playable_evidence_id,
			stop_requested_at, closing_started_at, ending_started_at, terminal_at, recorded_at,
			cleanup_status, cleanup_attempts, cleanup_last_error_class, cleanup_refs, evidence_refs)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25::jsonb,$26::jsonb)
		ON CONFLICT DO NOTHING`,
		rec.Identity.TenantID, rec.Identity.BusinessSessionID, rec.Identity.Generation, rec.Identity.RuntimeSessionID,
		rec.TerminalRecordID, rec.RecordHash, string(rec.TerminalPhase), string(rec.ReasonCode), failure,
		string(rec.BusinessOutcome), string(rec.Source), commandID, actorID, int64(rec.TerminalSequence),
		rec.FirstAIBroadcast, rec.FirstPlayableEvidenceID,
		utcPtr(rec.StopRequestedAt), utcPtr(rec.ClosingStartedAt), utcPtr(rec.EndingStartedAt),
		rec.TerminalAt.UTC().Truncate(time.Microsecond), rec.RecordedAt.UTC().Truncate(time.Microsecond),
		string(rec.Cleanup.Status), rec.Cleanup.Attempts, rec.Cleanup.LastErrorClass, string(cleanupRefs), string(evidence))
	return tag.RowsAffected() == 1, err
}

// terminalBinding is the authoritative binding of a runtime session id.
type terminalBinding struct {
	tenantID, sessionID string
	generationMatch     bool
}

// bindRuntimeSession asks the authoritative mapping (ai_runtime_sessions, through
// the SECURITY DEFINER ai_runtime_terminal_bind) who owns a runtime session id.
// The row is locked FOR SHARE until the transaction ends, so a concurrent
// restart cannot change the mapping between this check and the insert. It
// returns (nil, nil) when the runtime session id is not mapped at all.
func bindRuntimeSession(ctx context.Context, tx pgx.Tx, runtimeSessionID, generation string) (*terminalBinding, error) {
	var b terminalBinding
	err := tx.QueryRow(ctx,
		`SELECT bound_tenant_id::text, bound_session_id::text, generation_match FROM ai_runtime_terminal_bind($1, $2)`,
		runtimeSessionID, generation).Scan(&b.tenantID, &b.sessionID, &b.generationMatch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func sameUUID(a, b string) bool {
	x, errA := uuid.Parse(a)
	y, errB := uuid.Parse(b)
	return errA == nil && errB == nil && x == y
}

// RecordTerminal applies C-TERMINAL-001 precedence idempotently.
//
// The tenant is NEVER taken from the body: it is derived from the authoritative
// runtime-session mapping and the record is rejected (nothing written) when its
// claimed tenant or session differs. A redelivery of an already stored record
// is accepted even after the mapping moved on (its terminal_record_id is a
// hash over tenant, session, runtime session and generation, so it verifies
// itself); a NEW record must match the live generation. A refused record is
// audited and the audit is committed before the *TerminalRejection is returned.
func (r *postgresTerminalOutcomeRepository) RecordTerminal(ctx context.Context, rec executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) {
	if err := executioncontract.ValidateTerminalRecord(rec); err != nil {
		return domain.TerminalRecordResult{}, err
	}
	id := rec.Identity
	if _, err := uuid.Parse(id.TenantID); err != nil {
		return domain.TerminalRecordResult{}, fmt.Errorf("%w: tenant_id must be a UUID", executioncontract.ErrInvalidTerminalRecord)
	}
	if _, err := uuid.Parse(id.BusinessSessionID); err != nil {
		return domain.TerminalRecordResult{}, fmt.Errorf("%w: business_session_id must be a UUID", executioncontract.ErrInvalidTerminalRecord)
	}
	var result domain.TerminalRecordResult
	var rejection *domain.TerminalRejection
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	bound, err := bindRuntimeSession(ctx, tx, id.RuntimeSessionID, id.Generation)
	if err != nil {
		return result, err
	}
	tenant := id.TenantID
	if bound != nil {
		if !sameUUID(bound.tenantID, id.TenantID) || !sameUUID(bound.sessionID, id.BusinessSessionID) {
			return result, domain.ErrTerminalBindingMismatch
		}
		tenant = bound.tenantID
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenant); err != nil {
		return result, err
	}

	existing, err := selectTerminal(ctx, tx, tenant, id.BusinessSessionID, &id.Generation, true)
	if errors.Is(err, domain.ErrTerminalNotFound) {
		existing, err = nil, nil
	}
	if err != nil {
		return result, err
	}
	if existing == nil {
		if bound == nil {
			return result, domain.ErrTerminalUnknownSession
		}
		if !bound.generationMatch {
			return result, domain.ErrTerminalStaleGeneration
		}
		inserted, err := insertTerminal(ctx, tx, rec)
		if err != nil {
			return result, err
		}
		if inserted {
			stored, err := selectTerminal(ctx, tx, tenant, id.BusinessSessionID, &id.Generation, false)
			if err != nil {
				return result, err
			}
			result = domain.TerminalRecordResult{Status: "created", Record: *stored}
			return result, tx.Commit(ctx)
		}
		// Lost a race with a concurrent record for the same generation.
		if existing, err = selectTerminal(ctx, tx, tenant, id.BusinessSessionID, &id.Generation, true); err != nil {
			return result, err
		}
	}
	decision := executioncontract.ReduceTerminal(&existing.TerminalRecord, rec)
	switch decision.Action {
	case executioncontract.TerminalReplay:
		cleanup, cleanupChanged := executioncontract.ReduceCleanup(existing.Cleanup, rec.Cleanup)
		refs, refsChanged := executioncontract.MergeEvidenceRefs(existing.EvidenceRefs, rec.EvidenceRefs)
		stored := existing
		if cleanupChanged || refsChanged {
			if err := updateMutable(ctx, tx, id, cleanup, refs); err != nil {
				return result, err
			}
			if err := insertEvent(ctx, tx, rec, "cleanup_update", cleanupEventKey(cleanup, refs)); err != nil {
				return result, err
			}
			if stored, err = selectTerminal(ctx, tx, tenant, id.BusinessSessionID, &id.Generation, false); err != nil {
				return result, err
			}
		}
		result = domain.TerminalRecordResult{Status: "replayed", CleanupUpdated: cleanupChanged || refsChanged, Record: *stored}
	case executioncontract.TerminalReject:
		if err := insertEvent(ctx, tx, rec, string(decision.Audit), rec.RecordHash); err != nil {
			return result, err
		}
		stored := existing
		if decision.CleanupFailure && rec.FailureClass != nil {
			if cleanup, changed := executioncontract.ApplyLateFailure(existing.Cleanup, *rec.FailureClass); changed {
				if err := updateMutable(ctx, tx, id, cleanup, existing.EvidenceRefs); err != nil {
					return result, err
				}
				if stored, err = selectTerminal(ctx, tx, tenant, id.BusinessSessionID, &id.Generation, false); err != nil {
					return result, err
				}
			}
		}
		rejection = &domain.TerminalRejection{Reason: decision.Reason, Audit: decision.Audit, Existing: *stored}
	default:
		return result, fmt.Errorf("unexpected terminal decision %q", decision.Action)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.TerminalRecordResult{}, err
	}
	if rejection != nil {
		return domain.TerminalRecordResult{}, rejection
	}
	return result, nil
}

// MarkTerminalReconciled implements domain.TerminalReconciler (P0-FB-020): reconciled_at is
// set once, the first call wins, and a repeat is a no-op. The terminal core is untouched. It is refused with
// ErrTerminalStaleGeneration unless the record is the stream's current execution, verified under a lock held
// through the update.
func (r *postgresTerminalOutcomeRepository) MarkTerminalReconciled(ctx context.Context, tenantID, streamSessionID, generation string, at time.Time) error {
	if _, err := uuid.Parse(streamSessionID); err != nil {
		return fmt.Errorf("%w: business_session_id must be a UUID", executioncontract.ErrInvalidTerminalRecord)
	}
	return r.inTenantTx(ctx, tenantID, func(tx pgx.Tx) error {
		// P0-FB-019 step 3: the stamp is fenced by the CURRENT mapping in the same transaction. The bind
		// lookup FOR SHARE-locks the mapping row until commit, so the mapping cannot advance to another
		// generation between this check and the update, and a record of an older execution is never stamped.
		stored, err := selectTerminal(ctx, tx, tenantID, streamSessionID, &generation, true)
		if errors.Is(err, domain.ErrTerminalNotFound) {
			return nil // unknown or another tenant's record: nothing to stamp (unchanged contract)
		}
		if err != nil {
			return err
		}
		bound, err := bindRuntimeSession(ctx, tx, stored.Identity.RuntimeSessionID, generation)
		if err != nil {
			return err
		}
		if bound == nil || !bound.generationMatch || !sameUUID(bound.tenantID, tenantID) || !sameUUID(bound.sessionID, streamSessionID) {
			return domain.ErrTerminalStaleGeneration
		}
		_, err = tx.Exec(ctx, `
			UPDATE ai_runtime_terminal_outcomes SET reconciled_at = $4
			 WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 AND reconciled_at IS NULL`,
			tenantID, streamSessionID, generation, at.UTC().Truncate(time.Microsecond))
		return err
	})
}

// cleanupEventKey includes fill-only evidence, so equal-attempt progress is audited.
func cleanupEventKey(cleanup executioncontract.Cleanup, refs executioncontract.EvidenceRefs) string {
	raw, _ := json.Marshal(struct {
		Cleanup executioncontract.Cleanup
		Refs    executioncontract.EvidenceRefs
	}{cleanup, refs})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// MergeTerminalCleanup updates only an existing exact execution, under its tenant
// and row lock. The immutable producer record and canonical hash never change.
func (r *postgresTerminalOutcomeRepository) MergeTerminalCleanup(ctx context.Context, id executioncontract.Identity, incoming executioncontract.Cleanup) (bool, error) {
	var changed bool
	err := r.inTenantTx(ctx, id.TenantID, func(tx pgx.Tx) error {
		stored, err := selectTerminal(ctx, tx, id.TenantID, id.BusinessSessionID, &id.Generation, true)
		if err != nil {
			return err
		}
		if stored.Identity.RuntimeSessionID != id.RuntimeSessionID {
			return domain.ErrTerminalBindingMismatch
		}
		candidate := stored.TerminalRecord
		candidate.Cleanup = incoming
		if err := executioncontract.ValidateTerminalRecord(candidate); err != nil {
			return err
		}
		// Runtime and API count their independently owned cleanup attempts.
		// Their shared record keeps the maximum; an API attempt numbered one
		// can still fill refs or report a late failure after Runtime attempt three.
		incoming.Attempts = max(incoming.Attempts, stored.Cleanup.Attempts)
		cleanup, update := executioncontract.ReduceCleanup(stored.Cleanup, incoming)
		if stored.Cleanup.Status != executioncontract.CleanupFailed && incoming.Attempts > cleanup.Attempts {
			cleanup.Attempts = incoming.Attempts
			update = true // API attempts progress even after Runtime's owned teardown succeeded.
		}
		if !update {
			return nil
		}
		record := stored.TerminalRecord
		record.Cleanup = cleanup
		if err := executioncontract.ValidateTerminalRecord(record); err != nil {
			return err
		}
		if err := updateMutable(ctx, tx, id, cleanup, stored.EvidenceRefs); err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, record, "cleanup_update", cleanupEventKey(cleanup, stored.EvidenceRefs)); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}
