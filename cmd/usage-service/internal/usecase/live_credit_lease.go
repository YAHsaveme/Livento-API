package usecase

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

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
		if lots, ok := tx.(interface {
			LotHorizon(context.Context, time.Time) (*time.Time, error)
		}); ok {
			until, err := lots.LotHorizon(ctx, now)
			if err != nil {
				return err
			}
			if until != nil {
				grant = min(grant, until.Sub(now).Milliseconds())
			}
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
	if timed, ok := tx.(interface{ SetCreditTime(time.Time) }); ok {
		timed.SetCreditTime(now)
	}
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

// GoLiveCheck is the answer of a pre-publish check: would a first lease be granted and accepted right now.
type GoLiveCheck struct {
	Eligible    bool
	AvailableMS int64
	RequiredMS  int64
}

// GoLiveCheck runs the same availability computation as IssueLease (balance, upper-bound unsettled accrual of every
// open session, running leases) under the same tenant lock, for a session that does not exist yet, and reports whether
// a first lease of at least cfg.GoLiveMinLeaseMS (the runtime's accept floor) could be granted after keeping the closing reserve. It grants nothing; the
// only write is the idempotent expiry of lapsed leases that IssueLease also performs. The real lease still decides at
// start: two Lives of one tenant started at the same instant can both pass this check.
func (s *LiveCreditLeases) GoLiveCheck(ctx context.Context, tenantID string) (GoLiveCheck, error) {
	if _, err := uuid.Parse(tenantID); err != nil {
		return GoLiveCheck{}, ErrLiveCreditInvalid
	}
	tenantID = strings.ToLower(tenantID)
	var out GoLiveCheck
	err := s.store.InTenantTx(ctx, tenantID, func(tx LiveCreditTx) error {
		if err := tx.LockTenant(ctx); err != nil {
			return err
		}
		now := s.clock()
		if err := tx.ExpireLeases(ctx, now); err != nil {
			return err
		}
		available, err := s.available(ctx, tx, domain.LiveCreditIdentity{}, LiveCreditSettleResult{}, now)
		if err != nil {
			return err
		}
		required := s.cfg.ClosingReserveMS + s.cfg.GoLiveMinLeaseMS
		horizonAllows := true
		if lots, ok := tx.(interface {
			LotHorizon(context.Context, time.Time) (*time.Time, error)
		}); ok {
			until, err := lots.LotHorizon(ctx, now)
			if err != nil {
				return err
			}
			if until != nil {
				horizonAllows = until.Sub(now).Milliseconds() >= s.cfg.GoLiveMinLeaseMS
			}
		}
		out = GoLiveCheck{Eligible: available >= required && horizonAllows, AvailableMS: available, RequiredMS: required}
		return nil
	})
	return out, err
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

// Grant source labels recorded in the ledger basis. A purchase and an admin grant carry a
// mandatory reference (order id / command id) and a key namespace so the two callers can never
// collide with each other or with a test grant.
const (
	GrantSourceTest      = "test_grant"
	GrantSourcePurchase  = "purchase"
	GrantSourceAdmin     = "admin_grant"
	grantKeyPurchasePref = "order:"
	grantKeyAdminPref    = "admin:"
)

// GrantInput is one credit grant. BasisSource defaults to test_grant (the original H2 behaviour).
type GrantInput struct {
	AvailableAt *time.Time
	ExpiresAt   *time.Time
	TenantID    string
	AmountMS    int64
	Actor       string
	Reason      string
	Key         string
	BasisSource string
	BasisRef    string
}

// validateGrant normalizes and checks a grant. The 365-day cap bounds a single grant's amount; it
// is not an expiry policy (credit does not expire).
func validateGrant(in GrantInput) (GrantInput, error) {
	const maxGrantMS = int64(365 * 24 * 60 * 60 * 1000)
	if _, perr := uuid.Parse(in.TenantID); perr != nil || in.AmountMS <= 0 || in.AmountMS > maxGrantMS ||
		strings.TrimSpace(in.Actor) == "" || strings.TrimSpace(in.Reason) == "" ||
		strings.TrimSpace(in.Key) == "" || len(in.Key) > 200 ||
		utf8.RuneCountInString(in.Reason) > 64 || utf8.RuneCountInString(in.Actor) > 255 { // reason_code VARCHAR(64), actor_id
		return in, ErrLiveCreditInvalid
	}
	in.TenantID = strings.ToLower(in.TenantID)
	if in.BasisSource == "" {
		in.BasisSource = GrantSourceTest
	}
	ref := strings.TrimSpace(in.BasisRef)
	in.BasisRef = ref
	switch in.BasisSource {
	case GrantSourceTest:
		// A test grant may not squat on the purchase / admin key namespaces.
		if ref != "" || strings.HasPrefix(in.Key, grantKeyPurchasePref) || strings.HasPrefix(in.Key, grantKeyAdminPref) {
			return in, ErrLiveCreditInvalid
		}
	case GrantSourcePurchase:
		if ref == "" || len(ref) > 200 || !strings.HasPrefix(in.Key, grantKeyPurchasePref) {
			return in, ErrLiveCreditInvalid
		}
	case GrantSourceAdmin:
		if ref == "" || len(ref) > 200 || !strings.HasPrefix(in.Key, grantKeyAdminPref) {
			return in, ErrLiveCreditInvalid
		}
	default:
		return in, ErrLiveCreditInvalid
	}
	if in.ExpiresAt != nil && (in.AvailableAt == nil || !in.ExpiresAt.After(*in.AvailableAt)) {
		return in, ErrLiveCreditInvalid
	}
	return in, nil
}

// Grant records a test entitlement (H2): an auditable grant entry with the acting principal and
// the reason. The key makes a retry idempotent.
func (s *LiveCreditLeases) Grant(ctx context.Context, tenantID string, amountMS int64, actor, reason, key string) (balanceMS int64, replayed bool, err error) {
	return s.GrantWithBasis(ctx, GrantInput{TenantID: tenantID, AmountMS: amountMS, Actor: actor, Reason: reason, Key: key})
}

// GrantWithBasis is Grant with an explicit, validated basis (purchase / admin_grant / test_grant).
// A replay with the same key must match amount, actor, reason AND basis; anything else conflicts.
func (s *LiveCreditLeases) GrantWithBasis(ctx context.Context, in GrantInput) (balanceMS int64, replayed bool, err error) {
	in, err = validateGrant(in)
	if err != nil {
		return 0, false, err
	}
	basis := map[string]any{"source": in.BasisSource}
	if in.AvailableAt != nil {
		basis["available_at"] = in.AvailableAt.UTC().Format(time.RFC3339Nano)
	}
	if in.ExpiresAt != nil {
		basis["expires_at"] = in.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	if in.BasisRef != "" {
		basis["ref"] = in.BasisRef
	}
	entry := LiveCreditEntry{Kind: "grant", Direction: "credit", AmountMS: in.AmountMS, ReasonCode: in.Reason, ActorID: in.Actor,
		IdempotencyKey: "grant:" + in.Key, Basis: basis}
	err = s.store.InTenantTx(ctx, in.TenantID, func(tx LiveCreditTx) error {
		if err := tx.LockTenant(ctx); err != nil {
			return err
		}
		if timed, ok := tx.(interface{ SetCreditTime(time.Time) }); ok {
			timed.SetCreditTime(s.clock())
		}
		inserted, err := tx.InsertEntry(ctx, in.TenantID, entry)
		if err != nil {
			return err
		}
		if !inserted {
			prior, err := tx.EntryByKey(ctx, in.TenantID, entry.IdempotencyKey)
			if err != nil {
				return err
			}
			if prior == nil || prior.AmountMS != in.AmountMS || prior.ActorID != in.Actor || prior.ReasonCode != in.Reason ||
				!sameGrantBasis(prior.Basis, basis) {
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

// sameGrantBasis compares the two recorded basis fields. A ledger row written before basis refs
// existed carries only {"source":"test_grant"}.
func sameGrantBasis(prior, want map[string]any) bool {
	str := func(m map[string]any, k string) string {
		v, _ := m[k].(string)
		return v
	}
	return str(prior, "source") == str(want, "source") && str(prior, "ref") == str(want, "ref") && str(prior, "available_at") == str(want, "available_at") && str(prior, "expires_at") == str(want, "expires_at")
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
		if timed, ok := tx.(interface{ SetCreditTime(time.Time) }); ok {
			timed.SetCreditTime(now)
		}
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
