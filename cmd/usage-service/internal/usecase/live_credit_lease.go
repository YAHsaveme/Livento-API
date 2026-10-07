package usecase

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

const (
	LeaseDeniedExhausted = "entitlement_exhausted"
	LeaseDeniedClosed    = "session_closed"
	LeaseDeniedExpired   = "lease_expired"
	LeaseDeniedFinal     = "final_lease_issued"
	LeaseDeniedGap       = "evidence_gap_unresolved"
)

// LiveCreditLeases issues and renews bounded budget leases and keeps the grant ledger (D4).
type LiveCreditLeases struct {
	store      LiveCreditStore
	settlement *LiveCreditSettlement
	media      LiveCreditMediaSource
	cfg        LiveCreditConfig
	clock      func() time.Time
}

func NewLiveCreditLeases(store LiveCreditStore, settlement *LiveCreditSettlement, media LiveCreditMediaSource, cfg LiveCreditConfig, clock func() time.Time) *LiveCreditLeases {
	if clock == nil {
		clock = time.Now
	}
	return &LiveCreditLeases{store: store, settlement: settlement, media: media, cfg: cfg.withDefaults(), clock: clock}
}

type LeaseRequest struct {
	Identity   domain.LiveCreditIdentity
	RequestKey string
	// Final asks for the closing lease: closing_reserve + grace_cap, bounded by what is left.
	Final bool
}

type LeaseDecision struct {
	Granted     bool
	Reason      string // set when denied
	Lease       *LiveCreditLease
	AvailableMS int64
	Replayed    bool
}

// IssueLease issues or renews the lease of one identity. Under a per-tenant lock it first settles
// the identity through now, then grants min(lease_length, available - closing_reserve), where
//
//	available = credits - debits - sum(upper-bound unsettled accrual of every open session of the
//	            tenant) - sum(remaining time of the other sessions' active leases)
//
// so two concurrent sessions of one tenant can never together exceed the balance, and a missing
// report can never extend free live time (the accrual is the upper bound).
func (s *LiveCreditLeases) IssueLease(ctx context.Context, req LeaseRequest) (LeaseDecision, error) {
	id := req.Identity
	if _, err := uuid.Parse(id.TenantID); err != nil || id.BusinessSessionID == "" || id.RuntimeSessionID == "" || id.Generation == "" ||
		strings.TrimSpace(req.RequestKey) == "" || len(req.RequestKey) > 200 {
		return LeaseDecision{}, ErrLiveCreditInvalid
	}
	id.TenantID = strings.ToLower(id.TenantID)
	bound, err := s.store.BindRuntime(ctx, id.RuntimeSessionID)
	if err != nil {
		return LeaseDecision{}, err
	}
	if bound == nil || !strings.EqualFold(bound.TenantID, id.TenantID) || bound.BusinessSessionID != id.BusinessSessionID || bound.Generation != id.Generation {
		return LeaseDecision{}, ErrLiveCreditStale
	}
	media, err := s.media.MediaEvidence(ctx, id)
	if err != nil {
		return LeaseDecision{}, fmt.Errorf("read media evidence: %w", err)
	}
	var decision LeaseDecision
	err = s.store.InTenantTx(ctx, id.TenantID, func(tx LiveCreditTx) error {
		if err := tx.LockTenant(ctx); err != nil {
			return err
		}
		if prior, err := tx.LeaseByRequestKey(ctx, req.RequestKey); err != nil {
			return err
		} else if prior != nil {
			if prior.Identity != id || prior.Final != req.Final {
				return ErrLiveCreditConflict
			}
			decision = LeaseDecision{Granted: true, Lease: prior, Replayed: true}
			return nil
		}
		// now is read inside the transaction, after the tenant lock; settlement may clamp it forward.
		settled, err := s.settlement.settleInTx(ctx, tx, id, media, s.clock())
		if err != nil {
			return err
		}
		now := settled.Now
		if err := tx.ExpireLeases(ctx, now); err != nil {
			return err
		}
		deny := func(reason string) error { decision = LeaseDecision{Reason: reason}; return nil }
		// Evidence closed the session (phase:ending or terminal): nothing more may be leased, whether
		// or not accounting has finalized yet. A lapse of the lease itself is lease_expired below.
		if settled.Billable.Closed {
			return deny(LeaseDeniedClosed)
		}
		// Any durable supervisor decision (every failure class) closes the session for leases: a
		// surviving loop on another replica, or a recovery scan, can never extend a failed execution.
		if s.cfg.SupervisorEnabled {
			terminal, err := tx.SupervisorTerminal(ctx, id)
			if err != nil {
				return err
			}
			if terminal.Present {
				return deny(LeaseDeniedClosed)
			}
		}
		if settled.Billable.GapDecided {
			return deny(LeaseDeniedGap) // an unresolved evidence gap past the wait: nothing more is leased
		}
		prev, err := tx.LatestLease(ctx, id)
		if err != nil {
			return err
		}
		if prev != nil {
			if prev.Final {
				return deny(LeaseDeniedFinal)
			}
			// A lapsed lease of a session that has live evidence is never renewed (the Runtime
			// stopped at expiry). One that never went live (no start evidence) holds no billable
			// time: it was granted but unused (e.g. the push failed), so a fresh lease supersedes it
			// and a READY session is not wedged. The lapsed row stays as history (append-only).
			if !prev.GrantedUntil.After(now) && settled.Billable.Started {
				return deny(LeaseDeniedExpired)
			}
		}
		available, err := s.available(ctx, tx, id, settled, now)
		if err != nil {
			return err
		}
		var grant int64
		if req.Final {
			grant = min(s.cfg.ClosingReserveMS+s.cfg.GraceCapMS, available)
		} else {
			grant = min(s.cfg.LeaseMS, available-s.cfg.ClosingReserveMS)
		}
		if grant <= 0 {
			if err := tx.SetStopState(ctx, id, "entitlement_exhausted"); err != nil {
				return err
			}
			decision = LeaseDecision{Reason: LeaseDeniedExhausted, AvailableMS: available}
			return nil
		}
		next := LiveCreditLease{Identity: id, Sequence: 1, RequestKey: req.RequestKey, Final: req.Final, GrantedMS: grant,
			GrantedUntil: now.Add(time.Duration(grant) * time.Millisecond), Status: "active"}
		if prev != nil {
			next.Sequence = prev.Sequence + 1
		}
		stored, err := tx.InsertLease(ctx, next)
		if err != nil {
			return err
		}
		if settled.Meter.StopState == "entitlement_exhausted" {
			// an earlier denial was recorded; entitlement exists again, so the session is not stopped
			if err := tx.SetStopState(ctx, id, "none"); err != nil {
				return err
			}
		}
		decision = LeaseDecision{Granted: true, Lease: &stored, AvailableMS: available}
		return nil
	})
	return decision, err
}

func (s *LiveCreditLeases) available(ctx context.Context, tx LiveCreditTx, self domain.LiveCreditIdentity, selfSettled LiveCreditSettleResult, now time.Time) (int64, error) {
	credits, debits, err := tx.Balance(ctx)
	if err != nil {
		return 0, err
	}
	available := credits - debits
	meters, err := tx.OpenTenantMeters(ctx)
	if err != nil {
		return 0, err
	}
	for _, m := range meters {
		var upper int64
		if m.Identity == self {
			upper = selfSettled.Billable.UpperMS
		} else {
			media, err := tx.MediaEvidence(ctx, m.Identity) // same transaction: no second pool connection
			if err != nil {
				return 0, fmt.Errorf("read media evidence: %w", err)
			}
			evidence, err := tx.AcceptedEvidence(ctx, m.Identity)
			if err != nil {
				return 0, err
			}
			limit, err := tx.LeaseLimit(ctx, m.Identity, domain.LiveCreditStart(evidence, media))
			if err != nil {
				return 0, err
			}
			var lostAt *time.Time
			if s.cfg.SupervisorEnabled {
				terminal, err := tx.SupervisorTerminal(ctx, m.Identity)
				if err != nil {
					return 0, err
				}
				lostAt = terminal.LostAt()
			}
			upper = domain.Billable(domain.BillableInput{Evidence: evidence, Media: media, LeaseLimit: limit, LostAt: lostAt, Now: now, Policy: s.cfg.policy()}).UpperMS
		}
		if unsettled := upper - m.BilledMS; unsettled > 0 {
			available -= unsettled
		}
	}
	leases, err := tx.ActiveLeases(ctx, now)
	if err != nil {
		return 0, err
	}
	for _, l := range leases {
		if l.Identity != self {
			available -= l.GrantedUntil.Sub(now).Milliseconds()
		}
	}
	return available, nil
}

// RecordLiveness stores a positive liveness observation of an identity the API binds
// (P0-FB-020 D8). The instant is the supervisor's own clock, clamped so a skewed or malicious caller
// cannot move it into the future. It changes no ledger row: settlement only uses it as the end bound
// of an identity the supervisor later declares lost (018 D1).
func (s *LiveCreditLeases) RecordLiveness(ctx context.Context, id domain.LiveCreditIdentity, observedAt time.Time) error {
	if _, err := uuid.Parse(id.TenantID); err != nil || id.BusinessSessionID == "" || id.RuntimeSessionID == "" || id.Generation == "" || observedAt.IsZero() {
		return ErrLiveCreditInvalid
	}
	id.TenantID = strings.ToLower(id.TenantID)
	bound, err := s.store.BindRuntime(ctx, id.RuntimeSessionID)
	if err != nil {
		return err
	}
	if bound == nil || !strings.EqualFold(bound.TenantID, id.TenantID) || bound.BusinessSessionID != id.BusinessSessionID || bound.Generation != id.Generation {
		return ErrLiveCreditStale
	}
	now := s.clock()
	if observedAt.After(now) {
		observedAt = now // a liveness observation is never in the future
	}
	return s.store.InTenantTx(ctx, id.TenantID, func(tx LiveCreditTx) error {
		return tx.RecordLiveness(ctx, id, observedAt.UTC().Truncate(time.Millisecond))
	})
}

// Grant records a test entitlement (H2): an auditable grant entry with the acting principal and
// the reason. There is no plan catalog and no ConsumeEntitlement. The key makes a retry idempotent.
func (s *LiveCreditLeases) Grant(ctx context.Context, tenantID string, amountMS int64, actor, reason, key string) (balanceMS int64, replayed bool, err error) {
	const maxGrantMS = int64(365 * 24 * 60 * 60 * 1000)
	if _, perr := uuid.Parse(tenantID); perr != nil || amountMS <= 0 || amountMS > maxGrantMS ||
		strings.TrimSpace(actor) == "" || strings.TrimSpace(reason) == "" || strings.TrimSpace(key) == "" || len(key) > 200 {
		return 0, false, ErrLiveCreditInvalid
	}
	tenantID = strings.ToLower(tenantID)
	entry := LiveCreditEntry{Kind: "grant", Direction: "credit", AmountMS: amountMS, ReasonCode: reason, ActorID: actor,
		IdempotencyKey: "grant:" + key, Basis: map[string]any{"source": "test_grant"}}
	err = s.store.InTenantTx(ctx, tenantID, func(tx LiveCreditTx) error {
		inserted, err := tx.InsertEntry(ctx, tenantID, entry)
		if err != nil {
			return err
		}
		if !inserted {
			prior, err := tx.EntryByKey(ctx, tenantID, entry.IdempotencyKey)
			if err != nil {
				return err
			}
			if prior == nil || prior.AmountMS != amountMS || prior.ActorID != actor || prior.ReasonCode != reason {
				return ErrLiveCreditConflict
			}
			replayed = true
		}
		credits, debits, err := tx.Balance(ctx)
		balanceMS = credits - debits
		return err
	})
	return balanceMS, replayed, err
}

// Summary is the tenant's read-only Live Credit view: exact milliseconds, no credit number (H1).
func (s *LiveCreditLeases) Summary(ctx context.Context, tenantID string) (LiveCreditSummary, error) {
	if _, err := uuid.Parse(tenantID); err != nil {
		return LiveCreditSummary{}, ErrLiveCreditInvalid
	}
	tenantID = strings.ToLower(tenantID)
	now := s.clock()
	var out LiveCreditSummary
	err := s.store.InTenantTx(ctx, tenantID, func(tx LiveCreditTx) error {
		var err error
		if out, err = tx.Summary(ctx); err != nil {
			return err
		}
		leases, err := tx.ActiveLeases(ctx, now)
		for _, l := range leases {
			out.OutstandingLease += l.GrantedUntil.Sub(now).Milliseconds()
		}
		return err
	})
	return out, err
}
