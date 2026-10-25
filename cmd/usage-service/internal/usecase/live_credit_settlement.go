package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

// LiveCreditSettlement turns accepted evidence into append-only ledger entries (D3).
type LiveCreditSettlement struct {
	store LiveCreditStore
	media LiveCreditMediaSource
	cfg   LiveCreditConfig
	clock func() time.Time
}

func NewLiveCreditSettlement(store LiveCreditStore, media LiveCreditMediaSource, cfg LiveCreditConfig, clock func() time.Time) *LiveCreditSettlement {
	if clock == nil {
		clock = time.Now
	}
	return &LiveCreditSettlement{store: store, media: media, cfg: cfg.withDefaults(), clock: clock}
}

type LiveCreditSettleResult struct {
	Billable domain.BillableResult
	DeltaMS  int64
	Now      time.Time // the effective clock of this settlement
	Meter    LiveCreditMeter
}

// Settle computes the evidenced lower-bound total for one identity and appends the difference to
// the ledger: a usage debit for a positive delta, a late_evidence_correction credit for a negative
// one, and one zero-amount audit adjustment per audit reason. It is idempotent: a replay finds
// delta 0 and the audit keys already present.
func (s *LiveCreditSettlement) Settle(ctx context.Context, id domain.LiveCreditIdentity) (LiveCreditSettleResult, error) {
	media, err := s.media.MediaEvidence(ctx, id)
	if err != nil {
		return LiveCreditSettleResult{}, fmt.Errorf("read media evidence: %w", err)
	}
	var out LiveCreditSettleResult
	err = s.store.InTenantTx(ctx, id.TenantID, func(tx LiveCreditTx) error {
		// Same per-tenant lock as lease issuance, taken first (lock order: tenant lock, then the
		// meter row): a lease's balance and accrual reads can never interleave with a settlement.
		if err := tx.LockTenant(ctx); err != nil {
			return err
		}
		var err error
		// The clock is read inside the transaction, after the lock: a settler that waited must not
		// compute with a now that predates the settler it waited for (settleInTx also clamps).
		out, err = s.settleInTx(ctx, tx, id, media, s.clock())
		if err != nil {
			return err
		}
		// M5: queue the low / exhausted balance email in this same transaction. It is best effort by
		// construction: the store runs it inside a savepoint, so a failure there can never fail or
		// roll back the settlement, and it never changes what the settlement wrote.
		if n, ok := tx.(BalanceNoticeQueuer); ok {
			if nerr := n.QueueBalanceNotice(ctx); nerr != nil {
				if errors.Is(nerr, ErrBalanceNoticeSavepoint) {
					return nerr // the savepoint state is unknown: the transaction cannot be trusted, abort it
				}
				slog.Warn("balance notice was not queued", "error_kind", "queue_balance_notice")
			}
		}
		return nil
	})
	return out, err
}

// ErrBalanceNoticeSavepoint marks a failure of the savepoint itself (it could not be opened, rolled back or
// released). Unlike an ordinary insert error that was rolled back cleanly, it leaves the transaction in an unknown
// state, so the settlement must fail instead of continuing: it is retried, nothing is lost.
var ErrBalanceNoticeSavepoint = errors.New("balance notice savepoint failed")

// BalanceNoticeQueuer is an optional capability of a transaction: record, in the SAME transaction, the
// intent to email the tenant owner that the balance is low or exhausted. A store that does not have it
// (the in-memory test fakes) simply does not queue anything.
type BalanceNoticeQueuer interface {
	QueueBalanceNotice(ctx context.Context) error
}

func (s *LiveCreditSettlement) settleInTx(ctx context.Context, tx LiveCreditTx, id domain.LiveCreditIdentity, media *domain.LiveCreditMedia, now time.Time) (LiveCreditSettleResult, error) {
	if timed, ok := tx.(interface{ SetCreditTime(time.Time) }); ok {
		timed.SetCreditTime(now)
	}
	meter, err := tx.EnsureMeter(ctx, id) // takes the row lock
	if err != nil {
		return LiveCreditSettleResult{}, err
	}
	if meter.SettledAt != nil && now.Before(*meter.SettledAt) {
		now = *meter.SettledAt // never settle through an earlier time than an already committed settlement
	}
	if media != nil {
		// Sample the current ok observations into the append-only history, then settle against the
		// whole history (010 keeps only the latest value per source).
		for source, obs := range map[string][]time.Time{"media": media.MediaOKAt, "platform": media.PlatformOKAt} {
			for _, at := range obs {
				if err := tx.RecordObservation(ctx, id, source, at); err != nil {
					return LiveCreditSettleResult{}, err
				}
			}
		}
		history, platform, err := tx.Observations(ctx, id)
		if err != nil {
			return LiveCreditSettleResult{}, err
		}
		merged := *media
		merged.MediaOKAt, merged.PlatformOKAt = history, platform
		media = &merged
	}
	evidence, err := tx.AcceptedEvidence(ctx, id)
	if err != nil {
		return LiveCreditSettleResult{}, err
	}
	limit, err := tx.LeaseLimit(ctx, id, domain.LiveCreditStart(evidence, media))
	if err != nil {
		return LiveCreditSettleResult{}, err
	}
	var lostAt *time.Time
	if s.cfg.SupervisorEnabled {
		terminal, err := tx.SupervisorTerminal(ctx, id)
		if err != nil {
			return LiveCreditSettleResult{}, err
		}
		lostAt = terminal.LostAt()
	}
	res := domain.Billable(domain.BillableInput{Evidence: evidence, Media: media, LeaseLimit: limit, LostAt: lostAt, Now: now, Policy: s.cfg.policy()})

	basis := map[string]any{
		"lower_ms": res.LowerMS, "upper_ms": res.UpperMS, "end_reason": res.EndReason,
		"interval_ids": intervalIDs(evidence), "max_usage_sequence": maxSequence(evidence),
	}
	if media != nil {
		basis["media_evidence_id"] = media.MediaEvidenceID
	}
	var through *time.Time
	if !res.SettledThrough.IsZero() {
		t := res.SettledThrough
		through = &t
	}
	delta := res.LowerMS - meter.BilledMS
	if delta != 0 {
		entry := LiveCreditEntry{
			Identity: &id, Kind: "usage", Direction: "debit", AmountMS: delta, SettledThrough: through, Basis: basis,
			// The previous total is part of the key: the same (total, through) can recur after a
			// correction, and a key that ignored it would swallow that settlement.
			IdempotencyKey: domain.LiveCreditKey("lcs:", id.TenantID, id.BusinessSessionID, id.RuntimeSessionID, id.Generation,
				strconv.FormatInt(meter.SettleSeq, 10), strconv.FormatInt(meter.BilledMS, 10), strconv.FormatInt(res.LowerMS, 10), throughText(through)),
		}
		if delta < 0 {
			entry.Kind, entry.Direction, entry.AmountMS, entry.ReasonCode = "adjustment", "credit", -delta, "late_evidence_correction"
		}
		inserted, err := tx.InsertEntry(ctx, id.TenantID, entry)
		if err != nil {
			return LiveCreditSettleResult{}, err
		}
		if !inserted {
			return LiveCreditSettleResult{}, fmt.Errorf("settlement key already used while the meter disagrees (billed=%d total=%d)", meter.BilledMS, res.LowerMS)
		}
	}
	for _, reason := range res.Audits {
		_, err := tx.InsertEntry(ctx, id.TenantID, LiveCreditEntry{
			Identity: &id, Kind: "adjustment", Direction: "debit", AmountMS: 0, SettledThrough: through, Basis: basis,
			ReasonCode:     reason,
			IdempotencyKey: domain.LiveCreditKey("lca:", id.TenantID, id.BusinessSessionID, id.RuntimeSessionID, id.Generation, reason),
		})
		if err != nil {
			return LiveCreditSettleResult{}, err
		}
	}
	if lots, ok := tx.(interface {
		SettleLots(context.Context, domain.LiveCreditIdentity, []domain.LiveCreditWindow) error
	}); ok {
		if err := lots.SettleLots(ctx, id, res.Windows); err != nil {
			return LiveCreditSettleResult{}, err
		}
	}
	if err := tx.SaveMeter(ctx, id, res.LowerMS, through, res.Finalized, delta != 0, now); err != nil {
		return LiveCreditSettleResult{}, err
	}
	meter.BilledMS = res.LowerMS
	return LiveCreditSettleResult{Billable: res, DeltaMS: delta, Meter: meter, Now: now}, nil
}

func throughText(t *time.Time) string {
	if t == nil {
		return ""
	}
	return strconv.FormatInt(t.UnixMilli(), 10)
}

func intervalIDs(ev []domain.LiveCreditEvidence) []string {
	ids := make([]string, 0, len(ev))
	for _, e := range ev {
		ids = append(ids, e.IntervalID+"/"+e.Boundary)
	}
	return ids
}

func maxSequence(ev []domain.LiveCreditEvidence) int64 {
	var m int64
	for _, e := range ev {
		if e.UsageSequence > m {
			m = e.UsageSequence
		}
	}
	return m
}
