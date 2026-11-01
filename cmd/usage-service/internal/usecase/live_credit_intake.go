package usecase

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

// LiveCreditIntake reads durably stored usage-evidence rows (never Kafka), validates them, binds
// them to the identity the API currently holds, and records each exactly once (D2).
type LiveCreditIntake struct {
	store      LiveCreditStore
	settlement *LiveCreditSettlement
	cfg        LiveCreditConfig
	clock      func() time.Time
	logger     *slog.Logger
}

func NewLiveCreditIntake(store LiveCreditStore, settlement *LiveCreditSettlement, cfg LiveCreditConfig, clock func() time.Time, logger *slog.Logger) *LiveCreditIntake {
	if clock == nil {
		clock = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &LiveCreditIntake{store: store, settlement: settlement, cfg: cfg.withDefaults(), clock: clock, logger: logger}
}

type LiveCreditPassStats struct {
	Read, Skipped, Settled, Failed int
	ByStatus                       map[string]int
}

// RunOnce is one worker pass: intake the pending rows, then settle every identity that gained an
// accepted row and every open meter (time-based audits need no new evidence). A settlement error
// does not lose evidence: the intake rows are already durable and the meter stays open.
func (w *LiveCreditIntake) RunOnce(ctx context.Context) (LiveCreditPassStats, error) {
	stats := LiveCreditPassStats{ByStatus: map[string]int{}}
	rows, err := w.store.PendingEvidence(ctx, w.cfg.IntakeBatch)
	if err != nil {
		return stats, fmt.Errorf("read pending evidence: %w", err)
	}
	now := w.clock()
	touched := map[domain.LiveCreditIdentity]struct{}{}
	for _, row := range rows {
		stats.Read++
		rec, skip, err := w.decide(ctx, row, now)
		if err != nil {
			// one row's failure must not block every tenant's intake: log, count, continue
			w.logger.Error("live credit intake decide failed", "webhook_event_id", row.WebhookEventID, "error", err)
			stats.Failed++
			w.deferRow(ctx, row)
			continue
		}
		if skip {
			stats.Skipped++
			w.deferRow(ctx, row)
			continue
		}
		status, err := w.store.RecordIntake(ctx, rec, now)
		if err != nil {
			w.logger.Error("live credit intake record failed", "webhook_event_id", row.WebhookEventID, "tenant_id", row.TenantID, "error", err)
			stats.Failed++
			w.deferRow(ctx, row)
			continue
		}
		stats.ByStatus[status]++
		if status == IntakeConflict {
			w.logger.Warn("live credit evidence conflict: a different fact claims an existing interval", "webhook_event_id", row.WebhookEventID, "tenant_id", row.TenantID, "reason", rec.Reason)
		}
		if status == IntakeAccepted {
			touched[rec.Parsed.Identity] = struct{}{}
		}
	}
	open, err := w.store.OpenMeters(ctx, w.cfg.IntakeBatch)
	if err != nil {
		return stats, fmt.Errorf("list open meters: %w", err)
	}
	for _, id := range open {
		touched[id] = struct{}{}
	}
	var firstErr error
	for id := range touched {
		if _, err := w.settlement.Settle(ctx, id); err != nil {
			w.logger.Error("live credit settlement failed", "tenant_id", id.TenantID, "business_session_id", id.BusinessSessionID, "error", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		stats.Settled++
	}
	return stats, firstErr
}

// deferRow moves an undecided row out of the next passes for a short backoff, so the oldest waiting
// rows cannot fill every batch and hold later, decidable rows back. Best effort: if the deferral fails
// (for example the EXECUTE grant is missing) the row is simply read again next pass, as before.
func (w *LiveCreditIntake) deferRow(ctx context.Context, row LiveCreditPendingRow) {
	if err := w.store.DeferEvidence(ctx, row.WebhookEventID); err != nil {
		w.logger.Warn("live credit intake defer failed", "webhook_event_id", row.WebhookEventID, "error", err)
	}
}

// decide validates one row. skip is true for a row that must be retried on a later pass.
func (w *LiveCreditIntake) decide(ctx context.Context, row LiveCreditPendingRow, now time.Time) (LiveCreditIntakeRecord, bool, error) {
	rec := LiveCreditIntakeRecord{WebhookEventID: row.WebhookEventID, TenantID: row.TenantID}
	parsed, reason := domain.ParseLiveCreditEvidence(row.TenantID, row.EventID, row.Raw)
	if reason != "" {
		rec.Status, rec.Reason = IntakeInvalid, reason
		return rec, false, nil
	}
	rec.Parsed = &parsed
	id := parsed.Identity
	bound, err := w.store.BindRuntime(ctx, id.RuntimeSessionID)
	if err != nil {
		return rec, false, fmt.Errorf("bind runtime session: %w", err)
	}
	switch {
	case bound == nil || bound.Generation == "":
		// The API records the generation after the Runtime may already have reported. Wait, bounded.
		if now.Sub(row.ReceivedAt) < w.cfg.ReconciliationWait {
			return rec, true, nil
		}
		rec.Status, rec.Reason = IntakeStale, "unbound_runtime_session"
	case !strings.EqualFold(bound.TenantID, id.TenantID):
		rec.Status, rec.Reason = IntakeInvalid, "tenant_mismatch"
		rec.Parsed = nil
	case bound.BusinessSessionID != id.BusinessSessionID || bound.Generation != id.Generation:
		rec.Status, rec.Reason = IntakeStale, "stale_generation"
	}
	return rec, false, nil
}
