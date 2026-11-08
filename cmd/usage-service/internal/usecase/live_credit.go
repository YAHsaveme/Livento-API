package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/domain"
)

// P0-FB-018 S2-S4: Live Credit intake, settlement and leases. Every amount is exact milliseconds
// (H1); there is no price, credit conversion or rounding anywhere in this package.

var (
	ErrLiveCreditStale         = errors.New("live credit: stale generation or unbound identity")
	ErrLiveCreditInvalid       = errors.New("live credit: invalid request")
	ErrTenantLiveSessionActive = errors.New("live credit: the tenant has an open session, unsettled usage or an active lease")
	ErrLiveCreditConflict      = errors.New("live credit: idempotency key reused with different content")
)

// LiveCreditConfig holds the implementation defaults. The closing reserve (120000 ms) and the health
// staleness (60 s) are confirmed by Anh (2026-10-03); the lease length is a DR-CONFIG-001 default.
type LiveCreditConfig struct {
	// BillingStartEnabled gates charging until 010 media evidence is wired (default false).
	BillingStartEnabled bool
	// ClosingReserveMS is kept back from every lease so closing can finish (H3).
	// Default 120000 ms, confirmed by Anh 2026-10-03: it moves the stop point.
	ClosingReserveMS int64
	// GraceCapMS is the unbilled grace after zero entitlement. H3 sets it to 0 (disabled); this
	// slice has no unbilled-grace accounting, so it is not configurable and stays 0.
	GraceCapMS int64
	// LeaseMS is the length of one lease. DR-CONFIG-001 temporary default.
	LeaseMS int64
	// GoLiveMinLeaseMS is the smallest first lease the runtime accepts to start; it must equal ai-connector's
	// LIVE_CREDIT_RENEW_MARGIN (default 15 s). The go-live pre-check requires ClosingReserveMS + this much availability.
	GoLiveMinLeaseMS int64
	// ReconciliationWait is how long an unresolved sequence gap, or a start missing its
	// corroboration, may wait before it is audited as unbilled (H4, H5).
	ReconciliationWait time.Duration
	// HealthStaleness is the ok-observation horizon for UNKNOWN media/platform time (0 disables).
	// Default 60s (set by the env loader), confirmed by Anh 2026-10-03.
	HealthStaleness time.Duration
	// IntakeBatch bounds the rows one worker pass reads.
	IntakeBatch int
	// SupervisorEnabled (LIVENTO_FAILURE_SUPERVISOR_ENABLED, P0-FB-020) makes settlement and lease
	// issuance honor the API supervisor's terminal records. Off, no terminal table is read at all.
	SupervisorEnabled bool
}

func (c LiveCreditConfig) policy() domain.LiveCreditPolicy {
	return domain.LiveCreditPolicy{BillingStartEnabled: c.BillingStartEnabled, ReconciliationWait: c.ReconciliationWait, HealthStaleness: c.HealthStaleness}
}

// Validate rejects a configuration the lease loop could never satisfy: a first lease is at most LeaseMS long, and
// ai-connector refuses to start on a lease shorter than the renew margin, so a margin above LeaseMS makes every
// start (and the go-live pre-check, which requires the margin) impossible or misleading.
func (c LiveCreditConfig) Validate() error {
	c = c.withDefaults()
	if c.GoLiveMinLeaseMS > c.LeaseMS {
		return fmt.Errorf("LIVE_CREDIT_RENEW_MARGIN (%d ms) must not exceed the lease length (%d ms)", c.GoLiveMinLeaseMS, c.LeaseMS)
	}
	return nil
}

func (c LiveCreditConfig) withDefaults() LiveCreditConfig {
	if c.ClosingReserveMS <= 0 {
		c.ClosingReserveMS = 120000
	}
	if c.GoLiveMinLeaseMS <= 0 {
		c.GoLiveMinLeaseMS = 15000
	}
	if c.LeaseMS <= 0 {
		c.LeaseMS = 60000
	}
	if c.ReconciliationWait <= 0 {
		c.ReconciliationWait = 10 * time.Minute
	}
	if c.IntakeBatch <= 0 {
		c.IntakeBatch = 100
	}
	c.GraceCapMS = 0
	return c
}

// LiveCreditMediaSource is the MediaEvidence port (C-MEDIA-001 / 010). It returns nil when the API
// has no correlated first-broadcast evidence for the identity.
type LiveCreditMediaSource interface {
	MediaEvidence(ctx context.Context, id domain.LiveCreditIdentity) (*domain.LiveCreditMedia, error)
}

type LiveCreditPendingRow struct {
	WebhookEventID string
	TenantID       string
	EventID        string
	ReceivedAt     time.Time
	Raw            []byte
}

type LiveCreditBinding struct {
	TenantID          string
	BusinessSessionID string
	Generation        string // empty until the API has recorded the generation
}

const (
	IntakeAccepted  = "accepted"
	IntakeDuplicate = "duplicate"
	IntakeConflict  = "conflict"
	IntakeStale     = "stale"
	IntakeInvalid   = "invalid"
	intakeExists    = "exists" // another worker recorded the same webhook row first
)

// LiveCreditIntakeRecord is one decided row. Evidence is nil for an unparseable (invalid) row.
type LiveCreditIntakeRecord struct {
	WebhookEventID string
	TenantID       string
	Status         string // invalid, stale, or empty = decide accepted/duplicate/conflict in the store
	Reason         string
	Parsed         *domain.ParsedLiveCreditEvidence
}

type LiveCreditMeter struct {
	Identity       domain.LiveCreditIdentity
	BilledMS       int64
	SettledThrough *time.Time
	StopState      string
	FinalizedAt    *time.Time
	SettledAt      *time.Time // the injected clock of the last settlement
	SettleSeq      int64
}

type LiveCreditEntry struct {
	Identity       *domain.LiveCreditIdentity // nil for a grant
	Kind           string
	Direction      string
	AmountMS       int64
	SettledThrough *time.Time
	Basis          map[string]any
	ReasonCode     string
	ActorID        string
	IdempotencyKey string
}

type LiveCreditLease struct {
	LeaseID      string
	Identity     domain.LiveCreditIdentity
	Sequence     int64
	RequestKey   string
	Final        bool
	GrantedMS    int64
	GrantedUntil time.Time
	Status       string
}

// LiveCreditStore is the persistence port. InTenantTx runs fn in one transaction with
// app.current_tenant set; the other methods are the narrow cross-tenant system reads and the
// intake write.
type LiveCreditStore interface {
	PendingEvidence(ctx context.Context, limit int) ([]LiveCreditPendingRow, error)
	// DeferEvidence hides one pending row from PendingEvidence for a growing backoff (5 s up to 60 s), so
	// rows that cannot be decided yet never hold later rows back. It never decides or drops the row.
	DeferEvidence(ctx context.Context, webhookEventID string) error
	BindRuntime(ctx context.Context, runtimeSessionID string) (*LiveCreditBinding, error)
	RecordIntake(ctx context.Context, rec LiveCreditIntakeRecord, now time.Time) (string, error)
	OpenMeters(ctx context.Context, limit int) ([]domain.LiveCreditIdentity, error)
	InTenantTx(ctx context.Context, tenantID string, fn func(LiveCreditTx) error) error
}

type LiveCreditTx interface {
	LockTenant(ctx context.Context) error
	EnsureMeter(ctx context.Context, id domain.LiveCreditIdentity) (LiveCreditMeter, error)
	SaveMeter(ctx context.Context, id domain.LiveCreditIdentity, billedMS int64, settledThrough *time.Time, finalized, bumpSeq bool, now time.Time) error
	// MediaEvidence reads the 010 projection through THIS transaction: opening a second pool
	// connection while holding the tenant lock can deadlock a small pool.
	MediaEvidence(ctx context.Context, id domain.LiveCreditIdentity) (*domain.LiveCreditMedia, error)
	SetStopState(ctx context.Context, id domain.LiveCreditIdentity, state string) error
	OpenTenantMeters(ctx context.Context) ([]LiveCreditMeter, error)
	AcceptedEvidence(ctx context.Context, id domain.LiveCreditIdentity) ([]domain.LiveCreditEvidence, error)
	// RecordObservation appends an ok observation timestamp (deduped on value); Observations returns
	// every recorded one per source.
	RecordObservation(ctx context.Context, id domain.LiveCreditIdentity, source string, at time.Time) error
	Observations(ctx context.Context, id domain.LiveCreditIdentity) (media, platform []time.Time, err error)
	LeaseLimit(ctx context.Context, id domain.LiveCreditIdentity, start time.Time) (*time.Time, error)
	// SupervisorTerminal (P0-FB-020) reads the API supervisor's terminal record for the identity from
	// the 019 table inside this tenant transaction. A table that cannot be read is an ERROR
	// (ErrSupervisorTerminalUnreadable), never "no decision": billing must not silently continue.
	SupervisorTerminal(ctx context.Context, id domain.LiveCreditIdentity) (SupervisorTerminalState, error)
	// RecordLiveness moves last_liveness_at forward (never back); it has no ledger effect.
	RecordLiveness(ctx context.Context, id domain.LiveCreditIdentity, at time.Time) error
	InsertEntry(ctx context.Context, tenantID string, e LiveCreditEntry) (bool, error)
	EntryByKey(ctx context.Context, tenantID, key string) (*LiveCreditEntry, error)
	Balance(ctx context.Context) (credits, debits int64, err error)
	ExpireLeases(ctx context.Context, now time.Time) error
	ActiveLeases(ctx context.Context, now time.Time) ([]LiveCreditLease, error)
	LatestLease(ctx context.Context, id domain.LiveCreditIdentity) (*LiveCreditLease, error)
	LeaseByRequestKey(ctx context.Context, key string) (*LiveCreditLease, error)
	InsertLease(ctx context.Context, l LiveCreditLease) (LiveCreditLease, error)
	Summary(ctx context.Context) (LiveCreditSummary, error)
}

// SupervisorTerminalState: Present when ANY api_supervisor terminal exists for the identity (every
// failure class); LostAt is set only for runtime_lost / control_lost: the end of the last liveness,
// the zero time when none was ever evidenced.
type SupervisorTerminalState struct {
	Present      bool
	Lost         bool       // class runtime_lost or control_lost
	LastLiveness *time.Time // the meter's last_liveness_at, nil when never written
	TerminalAt   time.Time  // the supervisor's detection time
}

// LivenessContinuityTolerance: how far before the supervisor's FIRST conclusive fault observation the
// last liveness write may be (a few 30 s liveness intervals) for the writes to count as continuous.
const LivenessContinuityTolerance = 90 * time.Second

// LostAt is the end bound for a lost Runtime, applied ONLY when liveness was written CONTINUOUSLY up to
// the fault: 0 <= (terminal_at, the first conclusive fault observation) - last_liveness_at <=
// LivenessContinuityTolerance. A larger gap means writes failed while the Runtime may have kept
// broadcasting, so the window is unproven; a negative gap (liveness after the fault was first seen) is
// never trusted. In both cases nil: billing falls back to the lease limit and the unproven window
// stays billed (an operator adjustment can refund it). Missing evidence never refunds valid usage.
func (s SupervisorTerminalState) LostAt() *time.Time {
	if !s.Lost || s.LastLiveness == nil {
		return nil
	}
	if gap := s.TerminalAt.Sub(*s.LastLiveness); gap < 0 || gap > LivenessContinuityTolerance {
		return nil
	}
	at := s.LastLiveness.UTC()
	return &at
}

// ErrSupervisorTerminalUnreadable: supervisor awareness is on but the service role cannot SELECT the
// terminal table. Settlement and leases fail loudly (and are retried) instead of charging more.
var ErrSupervisorTerminalUnreadable = errors.New("live credit: the supervisor terminal table is not readable (grant SELECT on ai_runtime_terminal_outcomes)")

type LiveCreditLot struct {
	ID          string     `json:"id"`
	GrantedMS   int64      `json:"granted_ms"`
	RemainingMS int64      `json:"remaining_ms"`
	AvailableAt time.Time  `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

type LiveCreditSummary struct {
	Lots             []LiveCreditLot
	NearestExpiresAt *time.Time
	BalanceMS        int64
	GrantedMS        int64
	UsedMS           int64 // usage debits net of adjustments
	OutstandingLease int64 // ms still granted on active leases at `now`; filled by the service
	Sessions         []LiveCreditSessionSummary
	LastAdjustment   *LiveCreditAdjustment
}

type LiveCreditSessionSummary struct {
	BusinessSessionID string
	Generation        string
	BilledMS          int64
	SettledThrough    *time.Time
	StopState         string
	Finalized         bool
}

type LiveCreditAdjustment struct {
	ReasonCode string
	Direction  string
	AmountMS   int64
	CreatedAt  time.Time
}
