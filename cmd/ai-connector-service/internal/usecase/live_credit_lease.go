package usecase

// P0-FB-018 S5: the ai-connector side of Live Credit enforcement (D4, D5).
//
// usage-service owns the balance, the meter and the lease rows. This file only asks
// it for leases, hands each one to the Runtime, and, when no paid time is left, sends
// ONE system end (and, if closing overruns, one emergency_end). It does no credit arithmetic:
// balances and durations stay in usage-service. Everything is DEFAULT OFF: with
// LIVE_CREDIT_ENFORCEMENT unset no loop, gate or client is built and no call is made.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// CapabilityBudgetLease is advertised by the Runtime only when it enforces leases.
const CapabilityBudgetLease = "budget.lease.v1"

// Denial reasons returned by usage-service (cmd/usage-service live_credit_lease.go).
const (
	leaseDeniedExhausted = "entitlement_exhausted"
	leaseDeniedClosed    = "session_closed"
	leaseDeniedExpired   = "lease_expired"
	leaseDeniedFinal     = "final_lease_issued"
	leaseDeniedGap       = "evidence_gap_unresolved"
)

// LiveCreditLeaseConfig holds the lease loop numbers. ClosingReserveMS 120000 is confirmed by Anh
// (2026-10-03); the others are DR-CONFIG-001 implementation defaults.
type LiveCreditLeaseConfig struct {
	// ClosingReserveMS must equal usage-service LIVE_CREDIT_CLOSING_RESERVE_MS (default 120000).
	// A lease that leaves only the reserve above it is the last one: closing starts when it ends.
	ClosingReserveMS int64
	// RenewMargin: renew (or start closing) this long before the current lease expires.
	RenewMargin time.Duration
	// RetryInterval: wait after a failed usage-service or Runtime call.
	RetryInterval time.Duration
	// PollInterval: how often closing checks for phase:ending.
	PollInterval time.Duration
	// RecoverInterval: how often active sessions are re-scanned for a missing loop; the failed-scan
	// backoff starts at RetryInterval and doubles up to RecoverInterval.
	RecoverInterval time.Duration
	// RecoverPageSize: sessions per page of the recovery scan.
	RecoverPageSize int
	// PreLiveGrace: a session that has not claimed a start this long after the loop was armed
	// releases it (a READY session that never starts must not keep reserving tenant entitlement).
	PreLiveGrace time.Duration
	// PreLiveMax: bound on how long a claimed start may stay not-live before the loop is released.
	PreLiveMax time.Duration
}

func (c LiveCreditLeaseConfig) withDefaults() LiveCreditLeaseConfig {
	if c.ClosingReserveMS <= 0 {
		c.ClosingReserveMS = 120000
	}
	if c.RenewMargin <= 0 {
		c.RenewMargin = 15 * time.Second
	}
	if c.RetryInterval <= 0 {
		c.RetryInterval = 5 * time.Second
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 2 * time.Second
	}
	if c.RecoverInterval <= 0 {
		c.RecoverInterval = 30 * time.Second
	}
	if c.RecoverPageSize <= 0 {
		c.RecoverPageSize = 200
	}
	if c.PreLiveGrace <= 0 {
		c.PreLiveGrace = 60 * time.Second
	}
	if c.PreLiveMax <= 0 {
		c.PreLiveMax = 10 * time.Minute
	}
	return c
}

// maxSystemEndAttempts bounds the durable system end/emergency_end ids per identity and command.
const maxSystemEndAttempts = 8

// StartLeaseGate runs before autonomous start sends `start`.
type StartLeaseGate interface {
	BeforeStart(ctx context.Context, identity executioncontract.Identity, caps executioncontract.Capabilities) error
}

type LiveCreditLeaseRequest struct {
	Identity   executioncontract.Identity
	RequestKey string
	Final      bool
}

// LiveCreditLeaseDecision mirrors the usage-service lease response.
type LiveCreditLeaseDecision struct {
	Granted      bool
	Reason       string
	AvailableMS  int64
	LeaseID      string
	Sequence     int64
	GrantedMS    int64
	GrantedUntil time.Time
	Final        bool
}

// ErrLiveCreditStale: usage-service no longer binds this identity (409 stale_generation).
var ErrLiveCreditStale = errors.New("live credit identity is stale")

type LiveCreditLeaseClient interface {
	IssueLease(ctx context.Context, req LiveCreditLeaseRequest) (LiveCreditLeaseDecision, error)
}

// LeaseRuntime is the Runtime surface the loop needs.
type LeaseRuntime interface {
	GetExecution(ctx context.Context, runtimeSessionID string) (executioncontract.State, executioncontract.Capabilities, error)
	PushBudgetLease(ctx context.Context, runtimeSessionID string, req BudgetLeasePush) (BudgetLeaseAck, error)
}

// SystemEndCommander sends the system end/emergency_end (RequestSystemEnd).
type SystemEndCommander interface {
	RequestSystemEnd(ctx context.Context, tenantID, streamSessionID, commandID string, command executioncontract.Command, expectedGeneration string) (executioncontract.CommandOutcome, bool, error)
}

// HTTPLiveCreditClient calls usage-service POST /internal/v1/live-credits/leases.
type HTTPLiveCreditClient struct {
	baseURL string
	secret  string
	client  *http.Client
}

func NewHTTPLiveCreditClient(baseURL, secret string, timeout time.Duration) *HTTPLiveCreditClient {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &HTTPLiveCreditClient{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), secret: strings.TrimSpace(secret), client: &http.Client{Timeout: timeout}}
}

func (c *HTTPLiveCreditClient) IssueLease(ctx context.Context, req LiveCreditLeaseRequest) (LiveCreditLeaseDecision, error) {
	if c == nil || c.baseURL == "" || c.secret == "" {
		return LiveCreditLeaseDecision{}, fmt.Errorf("%w: live credit client is not configured", domain.ErrLiveCreditUnavailable)
	}
	body, _ := json.Marshal(map[string]any{
		"tenant_id": req.Identity.TenantID, "business_session_id": req.Identity.BusinessSessionID,
		"runtime_session_id": req.Identity.RuntimeSessionID, "generation": req.Identity.Generation,
		"request_key": req.RequestKey, "final": req.Final,
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/v1/live-credits/leases", bytes.NewReader(body))
	if err != nil {
		return LiveCreditLeaseDecision{}, fmt.Errorf("%w: %v", domain.ErrLiveCreditUnavailable, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return LiveCreditLeaseDecision{}, fmt.Errorf("%w: %v", domain.ErrLiveCreditUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	if resp.StatusCode == http.StatusConflict && strings.Contains(string(raw), "stale_generation") {
		return LiveCreditLeaseDecision{}, ErrLiveCreditStale
	}
	if resp.StatusCode != http.StatusOK {
		return LiveCreditLeaseDecision{}, fmt.Errorf("%w: usage-service returned %d", domain.ErrLiveCreditUnavailable, resp.StatusCode)
	}
	var envelope struct {
		Success bool `json:"success"`
		Data    struct {
			Decision    string `json:"decision"`
			Reason      string `json:"reason"`
			AvailableMS int64  `json:"available_ms"`
			Lease       *struct {
				LeaseID      string    `json:"lease_id"`
				Sequence     int64     `json:"sequence"`
				GrantedMS    int64     `json:"granted_ms"`
				GrantedUntil time.Time `json:"granted_until"`
				Final        bool      `json:"final"`
			} `json:"lease"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || !envelope.Success {
		return LiveCreditLeaseDecision{}, fmt.Errorf("%w: unreadable lease response", domain.ErrLiveCreditUnavailable)
	}
	d := envelope.Data
	switch {
	case d.Decision == "denied" && d.Reason != "":
		return LiveCreditLeaseDecision{Reason: d.Reason, AvailableMS: d.AvailableMS}, nil
	case d.Decision == "granted" && d.Lease != nil && d.Lease.LeaseID != "" && d.Lease.Sequence >= 1 && !d.Lease.GrantedUntil.IsZero():
		l := d.Lease
		return LiveCreditLeaseDecision{Granted: true, AvailableMS: d.AvailableMS, LeaseID: l.LeaseID, Sequence: l.Sequence,
			GrantedMS: l.GrantedMS, GrantedUntil: l.GrantedUntil.UTC(), Final: l.Final}, nil
	}
	return LiveCreditLeaseDecision{}, fmt.Errorf("%w: invalid lease decision", domain.ErrLiveCreditUnavailable)
}

// CanPrepare asks usage-service's go-live check (the same availability maths as lease issuance) whether the workspace
// has enough live minutes. It fails closed: an unreadable answer is "unavailable", never "eligible".
func (c *HTTPLiveCreditClient) CanPrepare(ctx context.Context, tenantID string) error {
	if c == nil || c.baseURL == "" || c.secret == "" {
		return fmt.Errorf("%w: live credit client is not configured", domain.ErrLiveCreditUnavailable)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/v1/live-credits/tenants/"+url.PathEscape(tenantID)+"/go-live-check", nil)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrLiveCreditUnavailable, err)
	}
	httpReq.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrLiveCreditUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	var envelope struct {
		Success bool `json:"success"`
		Data    struct {
			Eligible *bool `json:"eligible"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &envelope) != nil || !envelope.Success || envelope.Data.Eligible == nil {
		return fmt.Errorf("%w: usage-service go-live check unavailable (%d)", domain.ErrLiveCreditUnavailable, resp.StatusCode)
	}
	if !*envelope.Data.Eligible {
		return domain.ErrEntitlementExhausted
	}
	return nil
}

// CanPrepare makes the lease loop the PrepareCreditGate of the control usecase.
func (l *LiveCreditLeaseLoop) CanPrepare(ctx context.Context, tenantID string) error {
	if g, ok := l.usage.(PrepareCreditGate); ok {
		return g.CanPrepare(ctx, tenantID)
	}
	return fmt.Errorf("%w: live credit client cannot check the balance", domain.ErrLiveCreditUnavailable)
}

// LiveCreditLeaseLoop is the lease loop observer and the start gate.
type LiveCreditLeaseLoop struct {
	usage     LiveCreditLeaseClient
	runtime   LeaseRuntime
	cfg       LiveCreditLeaseConfig
	clock     func() time.Time
	sleep     func(ctx context.Context, d time.Duration) bool
	logger    *slog.Logger
	baseCtx   context.Context
	stopAll   context.CancelFunc
	mu        sync.Mutex
	commander SystemEndCommander
	runs      map[string]*leaseRun // by business (stream) session id
	supAware  bool                 // LIVENTO_FAILURE_SUPERVISOR_ENABLED: recovery honors supervisor decisions
	startMu   map[string]*sync.Mutex
	wg        sync.WaitGroup
}

func NewLiveCreditLeaseLoop(ctx context.Context, usage LiveCreditLeaseClient, runtime LeaseRuntime, cfg LiveCreditLeaseConfig, logger *slog.Logger) *LiveCreditLeaseLoop {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(ctx)
	return &LiveCreditLeaseLoop{usage: usage, runtime: runtime, cfg: cfg.withDefaults(), logger: logger, baseCtx: ctx, stopAll: cancel,
		clock: func() time.Time { return time.Now().UTC() },
		sleep: func(ctx context.Context, d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return false
			case <-t.C:
				return true
			}
		},
		runs: map[string]*leaseRun{}, startMu: map[string]*sync.Mutex{}}
}

// SetCommander wires the control usecase (built after the observer).
func (l *LiveCreditLeaseLoop) SetCommander(c SystemEndCommander) {
	l.mu.Lock()
	l.commander = c
	l.mu.Unlock()
}

// SetSupervisorAware makes the recovery scan skip executions with a supervisor decision or terminal
// evidence. Off (the default) the recovery behaves exactly as before P0-FB-020.
func (l *LiveCreditLeaseLoop) SetSupervisorAware(on bool) {
	l.mu.Lock()
	l.supAware = on
	l.mu.Unlock()
}

// Close stops every loop and waits for them.
func (l *LiveCreditLeaseLoop) Close() {
	l.stopAll()
	l.wg.Wait()
}

// Start implements RuntimeSessionObserver. Nothing is leased for a READY session:
// the first lease is taken by the start gate, immediately before `start`.
func (l *LiveCreditLeaseLoop) Start(*domain.AIRuntimeSession) {}

// Stop implements RuntimeSessionObserver.
func (l *LiveCreditLeaseLoop) Stop(streamSessionID string) {
	l.mu.Lock()
	r := l.runs[streamSessionID]
	delete(l.runs, streamSessionID)
	l.mu.Unlock()
	if r != nil {
		r.cancel()
	}
}

// ActiveSessionPager pages every active runtime session (keyset by id).
type ActiveSessionPager interface {
	ListActiveRuntimeSessionsAfter(ctx context.Context, afterID string, limit int) ([]*domain.AIRuntimeSession, error)
}

// Recover scans every active session once and arms the loop for each whose Runtime shows a
// claimed start and no terminal phase: warming/selling (renews), closing (resumes closing), and
// a claimed start still in READY/preparing (renews; closing waits until the session is live).
// usage-service owns the lease rows, so the first step simply renews; end commands are
// deterministic, so a recovery never double-ends. It returns an error if the listing or any
// session's Runtime read failed, so the caller retries; arming is idempotent.
func (l *LiveCreditLeaseLoop) Recover(ctx context.Context, pager ActiveSessionPager) error {
	var firstErr error
	after := ""
	for {
		page, err := pager.ListActiveRuntimeSessionsAfter(ctx, after, l.cfg.RecoverPageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			return firstErr
		}
		for _, session := range page {
			after = session.ID
			identity, err := executionIdentity(session)
			if err != nil {
				continue
			}
			if l.isSupervisorAware() && supervisorTerminalEvidence(session.Metadata, identity.Generation) {
				continue // a decided or terminal execution is never re-armed (P0-FB-020)
			}
			state, _, err := l.runtime.GetExecution(ctx, identity.RuntimeSessionID)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if state.Identity != identity || state.StartCommandID == "" {
				continue
			}
			switch state.Phase {
			case executioncontract.Preparing, executioncontract.Ready, executioncontract.Warming, executioncontract.Selling:
				l.arm(identity, nil, false)
			case executioncontract.Closing:
				l.arm(identity, nil, true)
			}
		}
	}
}

// RunRecovery repeats Recover until the first success (backoff RetryInterval doubling up to
// RecoverInterval), then every RecoverInterval so a session claimed later is picked up too.
func (l *LiveCreditLeaseLoop) RunRecovery(pager ActiveSessionPager) {
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		delay := l.cfg.RetryInterval
		for {
			if err := l.Recover(l.baseCtx, pager); err != nil {
				l.logger.Warn("live credit recovery scan failed, retrying", "error", err)
				delay = min(delay*2, l.cfg.RecoverInterval)
				if !l.sleep(l.baseCtx, delay) {
					return
				}
				continue
			}
			delay = l.cfg.RetryInterval
			if !l.sleep(l.baseCtx, l.cfg.RecoverInterval) {
				return
			}
		}
	}()
}

// BeforeStart acquires the first lease right before `start`, pushes it to the Runtime
// and arms renewal. Any failure refuses the start (fail closed, unlike BUDGET_FAIL_OPEN);
// the session stays READY and nothing is charged. A lease that could not be pushed is
// abandoned (it lapses unused; usage-service supersedes a never-started session's lapsed lease).
func (l *LiveCreditLeaseLoop) BeforeStart(ctx context.Context, identity executioncontract.Identity, caps executioncontract.Capabilities) error {
	if !caps.Supports(CapabilityBudgetLease) {
		return fmt.Errorf("%w: runtime lacks %s", domain.ErrLiveCreditUnavailable, CapabilityBudgetLease)
	}
	// One BeforeStart per session at a time: concurrent callers must not each take a lease.
	// ponytail: one small mutex per session id is kept for the process lifetime.
	l.mu.Lock()
	lock := l.startMu[identity.BusinessSessionID]
	if lock == nil {
		lock = &sync.Mutex{}
		l.startMu[identity.BusinessSessionID] = lock
	}
	l.mu.Unlock()
	lock.Lock()
	defer lock.Unlock()
	l.mu.Lock()
	existing := l.runs[identity.BusinessSessionID]
	l.mu.Unlock()
	if existing != nil && existing.id == identity {
		if existing.holdsLiveLease(l.clock()) {
			return nil // a retry of a start whose lease loop is running
		}
		// The loop exists but holds no live lease (renewals failing): fail closed.
		return fmt.Errorf("%w: no live lease", domain.ErrLiveCreditUnavailable)
	}
	decision, err := l.usage.IssueLease(ctx, LiveCreditLeaseRequest{Identity: identity, RequestKey: "s:" + uuid.NewString()})
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrLiveCreditUnavailable, err)
	}
	if !decision.Granted {
		if decision.Reason == leaseDeniedExhausted {
			return domain.ErrEntitlementExhausted
		}
		return fmt.Errorf("%w: lease denied: %s", domain.ErrLiveCreditUnavailable, decision.Reason)
	}
	if decision.GrantedMS < l.cfg.RenewMargin.Milliseconds() {
		// Only the closing reserve (plus a sliver) is left: not enough to run, so do not start.
		return domain.ErrEntitlementExhausted
	}
	var pushErr error
	for range 2 { // one immediate retry of the push
		if _, pushErr = l.runtime.PushBudgetLease(ctx, identity.RuntimeSessionID, pushOf(identity, decision)); pushErr == nil {
			break
		}
	}
	if pushErr != nil {
		return fmt.Errorf("%w: lease push failed: %v", domain.ErrLiveCreditUnavailable, pushErr)
	}
	l.arm(identity, &decision, false)
	return nil
}

func pushOf(identity executioncontract.Identity, d LiveCreditLeaseDecision) BudgetLeasePush {
	return BudgetLeasePush{Identity: identity, LeaseID: d.LeaseID, Sequence: d.Sequence, ExpiresAt: d.GrantedUntil.UTC().Format(time.RFC3339Nano)}
}

type leaseRun struct {
	id     executioncontract.Identity
	cancel context.CancelFunc

	mu         sync.Mutex // guards lastUntil for BeforeStart's read
	lastUntil  time.Time
	haveLease  bool
	lastLease  bool // the lease in hand leaves only the closing reserve above it
	pending    *LiveCreditLeaseDecision
	closing    bool
	endDone    bool
	haveFinal  bool
	finalUntil time.Time
	emergency  bool
	attempts   map[executioncontract.Command]int
	armedAt    time.Time
}

func (r *leaseRun) holdsLiveLease(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.haveLease && r.lastUntil.After(now)
}

func (l *LiveCreditLeaseLoop) arm(identity executioncontract.Identity, first *LiveCreditLeaseDecision, closing bool) {
	l.mu.Lock()
	if old := l.runs[identity.BusinessSessionID]; old != nil {
		if old.id == identity {
			l.mu.Unlock()
			return
		}
		old.cancel() // a newer generation replaces it
	}
	ctx, cancel := context.WithCancel(l.baseCtx)
	r := &leaseRun{id: identity, cancel: cancel, closing: closing}
	if first != nil {
		r.lastUntil, r.haveLease = first.GrantedUntil, true
		r.lastLease = l.lastNormalLease(*first)
	}
	l.runs[identity.BusinessSessionID] = r
	l.mu.Unlock()
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		defer func() {
			l.mu.Lock()
			if l.runs[identity.BusinessSessionID] == r {
				delete(l.runs, identity.BusinessSessionID)
			}
			l.mu.Unlock()
		}()
		for {
			delay, done := l.step(ctx, r)
			if done || !l.sleep(ctx, delay) {
				return
			}
		}
	}()
}

// lastNormalLease: nothing but the closing reserve is left above this lease. The time
// check is on the Runtime-visible lease: when it nears expiry the loop closes instead of
// renewing, so the end lands before the Runtime's own lease expiry.
func (l *LiveCreditLeaseLoop) lastNormalLease(d LiveCreditLeaseDecision) bool {
	return d.AvailableMS-l.cfg.ClosingReserveMS <= d.GrantedMS
}

// step is one deterministic pass; the goroutine just repeats it after the returned delay.
func (l *LiveCreditLeaseLoop) step(ctx context.Context, r *leaseRun) (time.Duration, bool) {
	now := l.clock()
	if r.pending != nil {
		if done, delay := l.pushPending(ctx, r, now); done || delay > 0 {
			return delay, done
		}
	}
	if !r.closing {
		if r.haveLease {
			if due := r.lastUntil.Add(-l.cfg.RenewMargin); now.Before(due) {
				return due.Sub(now), false
			}
			if r.lastLease {
				r.closing = true
			}
		}
		if !r.closing {
			if l.preLiveOver(ctx, r, now) {
				return 0, true
			}
			return l.renew(ctx, r, now)
		}
	}
	if r.armedAt.IsZero() {
		r.armedAt = now
	}
	if !r.endDone {
		// Never send the system end before the session is live: the Runtime would reject it
		// durably (invalid_lifecycle_state).
		switch l.liveness(ctx, r) {
		case livenessOver:
			return 0, true
		case livenessWait:
			// Not live: there is nothing to end. When the Runtime lease lapses (or the claimed
			// start never goes live) release the loop instead of entering closing.
			if (r.haveLease && !now.Before(r.lastUntil)) || now.Sub(r.armedAt) >= l.cfg.PreLiveMax {
				return 0, true
			}
			return l.cfg.RetryInterval, false
		case livenessUnknown:
			return l.cfg.RetryInterval, false
		}
	}
	return l.closeOut(ctx, r, now)
}

// preLiveOver decides, before a renewal, whether the loop should be released: the execution is
// terminal or another generation, a start was never claimed within PreLiveGrace, or a claimed
// start has not gone live within PreLiveMax. A Runtime read error never releases.
func (l *LiveCreditLeaseLoop) preLiveOver(ctx context.Context, r *leaseRun, now time.Time) bool {
	if r.armedAt.IsZero() {
		r.armedAt = now
	}
	state, _, err := l.runtime.GetExecution(ctx, r.id.RuntimeSessionID)
	if err != nil {
		return false
	}
	if state.Identity != r.id {
		return true
	}
	switch state.Phase {
	case executioncontract.Warming, executioncontract.Selling, executioncontract.Closing:
		return false
	case executioncontract.Preparing, executioncontract.Ready:
		if state.StartCommandID == "" {
			return now.Sub(r.armedAt) >= l.cfg.PreLiveGrace
		}
		return now.Sub(r.armedAt) >= l.cfg.PreLiveMax
	}
	return true // ending, ended, failed
}

type liveness int

const (
	livenessLive    liveness = iota
	livenessWait             // start claimed, not live yet
	livenessUnknown          // the Runtime could not be read
	livenessOver             // never started, or already ending/terminal/another generation
)

func (l *LiveCreditLeaseLoop) liveness(ctx context.Context, r *leaseRun) liveness {
	state, _, err := l.runtime.GetExecution(ctx, r.id.RuntimeSessionID)
	switch {
	case err != nil:
		return livenessUnknown
	case state.Identity != r.id:
		return livenessOver
	}
	switch state.Phase {
	case executioncontract.Warming, executioncontract.Selling, executioncontract.Closing:
		return livenessLive
	case executioncontract.Preparing, executioncontract.Ready:
		if state.StartCommandID == "" {
			return livenessOver // never started: a later start runs the gate again
		}
		return livenessWait
	}
	return livenessOver
}

func (l *LiveCreditLeaseLoop) renew(ctx context.Context, r *leaseRun, now time.Time) (time.Duration, bool) {
	decision, err := l.usage.IssueLease(ctx, LiveCreditLeaseRequest{Identity: r.id, RequestKey: "r:" + uuid.NewString()})
	if err != nil {
		if errors.Is(err, ErrLiveCreditStale) {
			return 0, true
		}
		// Fail closed: no new lease. The Runtime lease runs out and the Runtime ends itself.
		l.logger.Warn("live credit renewal failed", "stream_session_id", r.id.BusinessSessionID, "error", err)
		return l.cfg.RetryInterval, false
	}
	if !decision.Granted {
		switch decision.Reason {
		case leaseDeniedExhausted, leaseDeniedFinal:
			r.closing = true
			return 0, false
		default: // session_closed, lease_expired, evidence_gap_unresolved: nothing more is leased
			l.logger.Info("live credit renewal stopped", "stream_session_id", r.id.BusinessSessionID, "reason", decision.Reason)
			return 0, true
		}
	}
	r.mu.Lock()
	r.lastUntil, r.haveLease, r.lastLease = decision.GrantedUntil, true, l.lastNormalLease(decision)
	r.mu.Unlock()
	r.pending = &decision
	return 0, false
}

// pushPending hands a granted lease to the Runtime. It returns (done, retry delay).
func (l *LiveCreditLeaseLoop) pushPending(ctx context.Context, r *leaseRun, now time.Time) (bool, time.Duration) {
	lease := *r.pending
	_, err := l.runtime.PushBudgetLease(ctx, r.id.RuntimeSessionID, pushOf(r.id, lease))
	if err == nil {
		r.pending = nil
		return false, 0
	}
	var httpErr *AIRuntimeHTTPError
	if errors.As(err, &httpErr) {
		switch {
		case httpErr.StatusCode == http.StatusConflict && (strings.Contains(httpErr.Detail, "stale_generation") || strings.Contains(httpErr.Detail, "already_terminal")):
			return true, 0 // another generation, or the execution is over
		case httpErr.StatusCode == http.StatusUnprocessableEntity:
			l.logger.Error("runtime rejected the lease expiry", "stream_session_id", r.id.BusinessSessionID, "detail", httpErr.Detail)
			r.pending = nil
			return false, l.cfg.RetryInterval
		}
	}
	l.logger.Warn("lease push failed", "stream_session_id", r.id.BusinessSessionID, "error", err)
	if !lease.GrantedUntil.After(now) {
		r.pending = nil // expired unpushed: a fresh lease is the only way on
	}
	return false, l.cfg.RetryInterval
}

// closeOut is D5: one system end, the final lease, then the overrun guard.
func (l *LiveCreditLeaseLoop) closeOut(ctx context.Context, r *leaseRun, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	commander := l.commander
	l.mu.Unlock()
	if commander == nil {
		l.logger.Error("live credit loop has no command sender", "stream_session_id", r.id.BusinessSessionID)
		return l.cfg.RetryInterval, false
	}
	send := func(command executioncontract.Command) (sent, done bool) {
		if r.attempts == nil {
			r.attempts = map[executioncontract.Command]int{}
		}
		for {
			if r.attempts[command] >= maxSystemEndAttempts {
				// A Runtime that keeps rejecting must not create unbounded durable rows (the counter is
				// memory-only, but attempts 0..max-1 replay from storage, so the total stays bounded).
				l.logger.Error("live credit system command gave up after repeated lifecycle rejections",
					"stream_session_id", r.id.BusinessSessionID, "command", command, "attempts", r.attempts[command])
				return true, false
			}
			outcome, _, err := commander.RequestSystemEnd(ctx, r.id.TenantID, r.id.BusinessSessionID,
				executioncontract.LiveCreditCommandIDAttempt(r.id, command, r.attempts[command]), command, r.id.Generation)
			switch {
			case errors.Is(err, domain.ErrExecutionCommandConflict):
				l.logger.Error("live credit end command_id conflict", "stream_session_id", r.id.BusinessSessionID)
				return true, false
			case err != nil:
				l.logger.Warn("live credit system command failed", "stream_session_id", r.id.BusinessSessionID, "command", command, "error", err)
				return false, false
			case outcome.Status == "rejected" && outcome.ReasonCode == executioncontract.ReasonInvalidLifecycleState:
				r.attempts[command]++ // a durable rejection is final for that id: the next attempt uses a new one
				continue
			case outcome.Status == "rejected" && (outcome.ReasonCode == executioncontract.ReasonAlreadyTerminal || outcome.ReasonCode == executioncontract.ReasonStaleGeneration):
				return true, true
			case outcome.Status == "applied" || outcome.Status == "accepted":
				return true, false
			}
			l.logger.Warn("live credit system command rejected", "stream_session_id", r.id.BusinessSessionID, "command", command, "reason", outcome.ReasonCode)
			return false, false
		}
	}
	if !r.endDone {
		sent, done := send(executioncontract.End)
		if done {
			return 0, true
		}
		r.endDone = sent
	}
	if !r.haveFinal {
		decision, err := l.usage.IssueLease(ctx, LiveCreditLeaseRequest{Identity: r.id, Final: true, RequestKey: "final:" + leaseKeyHash(r.id)})
		switch {
		case errors.Is(err, ErrLiveCreditStale):
			return 0, true
		case err != nil:
			l.logger.Warn("final lease failed", "stream_session_id", r.id.BusinessSessionID, "error", err)
			return l.cfg.RetryInterval, false
		case !decision.Granted && decision.Reason == leaseDeniedClosed:
			return 0, true
		case !decision.Granted:
			r.finalUntil, r.haveFinal = now, true // nothing left to cover the closing
		default:
			r.finalUntil, r.haveFinal = decision.GrantedUntil, true
			r.pending = &decision
			return 0, false
		}
	}
	if state, _, err := l.runtime.GetExecution(ctx, r.id.RuntimeSessionID); err == nil {
		if state.Identity != r.id || state.Phase == executioncontract.Ending || state.Phase == executioncontract.Ended || state.Phase == executioncontract.Failed {
			return 0, true
		}
	}
	if !now.Before(r.finalUntil) {
		if !r.emergency {
			sent, done := send(executioncontract.EmergencyEnd)
			if done {
				return 0, true
			}
			r.emergency = sent
		}
		return l.cfg.PollInterval, false
	}
	return min(l.cfg.PollInterval, r.finalUntil.Sub(now)), false
}

func leaseKeyHash(i executioncontract.Identity) string {
	return strings.TrimPrefix(executioncontract.LiveCreditCommandID(i, executioncontract.End), "lce:")
}

// MultiObserver fans one session event out to several observers (event bridge + lease loop).
type MultiObserver []RuntimeSessionObserver

func (m MultiObserver) Start(s *domain.AIRuntimeSession) {
	for _, o := range m {
		o.Start(s)
	}
}

func (m MultiObserver) Stop(id string) {
	for _, o := range m {
		o.Stop(id)
	}
}

func (l *LiveCreditLeaseLoop) isSupervisorAware() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.supAware
}

// LeaseExpiry reports when the lease this loop holds for the identity ends (P0-FB-020 F4). It
// is false when the loop holds no lease for that exact identity.
func (l *LiveCreditLeaseLoop) LeaseExpiry(identity executioncontract.Identity) (time.Time, bool) {
	l.mu.Lock()
	r := l.runs[identity.BusinessSessionID]
	l.mu.Unlock()
	if r == nil || r.id != identity {
		return time.Time{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastUntil, r.haveLease
}
