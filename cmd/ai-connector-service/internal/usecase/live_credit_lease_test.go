package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

const (
	testReserve = int64(120000)
	testLease   = int64(60000)
	leaseCaps   = "command.end"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeUsage models the usage-service lease semantics (no clock-based settlement: the test
// lowers balance itself): grant = min(lease, available-reserve); final = min(reserve, available);
// available excludes the other sessions' outstanding leases of the tenant.
type fakeUsage struct {
	mu      sync.Mutex
	clock   *fakeClock
	balance int64
	out     map[string]int64
	calls   []LiveCreditLeaseRequest
	err     error
	finals  map[string]LiveCreditLeaseDecision
	seq     map[string]int64
	events  *[]string
	// started: the session has live evidence (usage-service Billable.Started); a lapsed lease of a
	// started session is denied lease_expired, a never-started one is superseded.
	started bool
	delay   time.Duration // slows every call so concurrent callers overlap
	until   map[string]time.Time
}

func newFakeUsage(clock *fakeClock, balance int64) *fakeUsage {
	return &fakeUsage{clock: clock, balance: balance, out: map[string]int64{}, finals: map[string]LiveCreditLeaseDecision{}, seq: map[string]int64{}, until: map[string]time.Time{}}
}

func (u *fakeUsage) IssueLease(_ context.Context, req LiveCreditLeaseRequest) (LiveCreditLeaseDecision, error) {
	time.Sleep(u.delay)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, req)
	if u.events != nil {
		*u.events = append(*u.events, "lease")
	}
	if u.err != nil {
		return LiveCreditLeaseDecision{}, u.err
	}
	avail := u.balance
	for session, outstanding := range u.out {
		if session != req.Identity.BusinessSessionID {
			avail -= outstanding
		}
	}
	if req.Final {
		if prior, ok := u.finals[req.RequestKey]; ok {
			return prior, nil
		}
	}
	if prev, ok := u.until[req.Identity.BusinessSessionID]; ok && !prev.After(u.clock.Now()) && u.started {
		return LiveCreditLeaseDecision{Reason: leaseDeniedExpired}, nil
	}
	grant := min(testLease, avail-testReserve)
	if req.Final {
		grant = min(testReserve, avail)
	}
	if grant <= 0 {
		return LiveCreditLeaseDecision{Reason: leaseDeniedExhausted, AvailableMS: avail}, nil
	}
	u.seq[req.Identity.BusinessSessionID]++
	u.out[req.Identity.BusinessSessionID] = grant
	u.until[req.Identity.BusinessSessionID] = u.clock.Now().Add(time.Duration(grant) * time.Millisecond)
	d := LiveCreditLeaseDecision{Granted: true, AvailableMS: avail, LeaseID: "lease-" + req.Identity.BusinessSessionID, Sequence: u.seq[req.Identity.BusinessSessionID],
		GrantedMS: grant, GrantedUntil: u.clock.Now().Add(time.Duration(grant) * time.Millisecond), Final: req.Final}
	if req.Final {
		u.finals[req.RequestKey] = d
	}
	return d, nil
}

func (u *fakeUsage) callCount() int { u.mu.Lock(); defer u.mu.Unlock(); return len(u.calls) }

// leaseRuntime wraps the rescue Runtime double with the budget-lease endpoint.
type leaseRuntime struct {
	*rescueRuntime
	pmu     sync.Mutex
	pushes  []BudgetLeasePush
	stored  int64
	pushErr func(BudgetLeasePush) error
	events  *[]string
	pushed  chan struct{}
}

func (r *leaseRuntime) PushBudgetLease(_ context.Context, _ string, req BudgetLeasePush) (BudgetLeaseAck, error) {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	if r.events != nil {
		*r.events = append(*r.events, "push")
	}
	r.pushes = append(r.pushes, req)
	if r.pushErr != nil {
		if err := r.pushErr(req); err != nil {
			return BudgetLeaseAck{}, err
		}
	}
	var ack BudgetLeaseAck
	ack.Lease.LeaseID, ack.Lease.Sequence, ack.Lease.ExpiresAt = req.LeaseID, req.Sequence, req.ExpiresAt
	ack.Applied = req.Sequence > r.stored
	if ack.Applied {
		r.stored = req.Sequence
	}
	if r.pushed != nil {
		select {
		case r.pushed <- struct{}{}:
		default:
		}
	}
	return ack, nil
}

func (r *leaseRuntime) pushCount() int { r.pmu.Lock(); defer r.pmu.Unlock(); return len(r.pushes) }

type leaseRig struct {
	control *aiRuntimeControlUsecase
	runtime *leaseRuntime
	repo    *memoryCommandRepo
	ending  *recordingEnding
	usage   *fakeUsage
	loop    *LiveCreditLeaseLoop
	clock   *fakeClock
	id      executioncontract.Identity
	events  []string
}

func newLeaseRig(t *testing.T, balance int64) *leaseRig {
	t.Helper()
	control, rt, repo, ending, id := rescueFixture(t, leaseCaps, "command.emergency_end", CapabilityBudgetLease)
	clock := &fakeClock{t: time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)}
	rig := &leaseRig{control: control, repo: repo, ending: ending, clock: clock, id: id}
	rig.runtime = &leaseRuntime{rescueRuntime: rt, events: &rig.events, pushed: make(chan struct{}, 16)}
	rig.usage = newFakeUsage(clock, balance)
	rig.usage.events = &rig.events
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	rig.loop = NewLiveCreditLeaseLoop(ctx, rig.usage, rig.runtime, LiveCreditLeaseConfig{ClosingReserveMS: testReserve}, nil)
	rig.loop.clock = clock.Now
	rig.loop.sleep = func(ctx context.Context, _ time.Duration) bool { <-ctx.Done(); return false }
	rig.loop.SetCommander(control)
	t.Cleanup(rig.loop.Close)
	return rig
}

func (r *leaseRig) run(identity executioncontract.Identity) *leaseRun {
	return &leaseRun{id: identity, cancel: func() {}}
}

// drive repeats step while it asks for no wait, and returns the first non-zero delay.
func (r *leaseRig) drive(run *leaseRun) (time.Duration, bool) {
	for range 20 {
		delay, done := r.loop.step(context.Background(), run)
		if done || delay > 0 {
			return delay, done
		}
	}
	panic("step never settled")
}

func (r *leaseRig) endCalls(command executioncontract.Command) []executioncontract.CommandRequest {
	r.runtime.mu.Lock()
	defer r.runtime.mu.Unlock()
	var out []executioncontract.CommandRequest
	for _, c := range r.runtime.calls {
		if c.Command == command {
			out = append(out, c)
		}
	}
	return out
}

func TestLeaseRenewalCadenceAndPushShapes(t *testing.T) {
	rig := newLeaseRig(t, 10*testReserve)
	run := rig.run(rig.id)
	delay, done := rig.drive(run)
	if done || delay != 45*time.Second { // 60 s lease minus the 15 s renew margin
		t.Fatalf("first cycle: %v %v", delay, done)
	}
	rig.clock.Add(delay)
	if delay, _ = rig.drive(run); delay != 45*time.Second || rig.usage.callCount() != 2 {
		t.Fatalf("second cycle: %v calls=%d", delay, rig.usage.callCount())
	}
	if len(rig.runtime.pushes) != 2 {
		t.Fatalf("pushes: %d", len(rig.runtime.pushes))
	}
	first, second := rig.runtime.pushes[0], rig.runtime.pushes[1]
	if first.Identity != rig.id || first.LeaseID == "" || first.Sequence != 1 || second.Sequence != 2 {
		t.Fatalf("push shape: %+v %+v", first, second)
	}
	expiry, err := time.Parse(time.RFC3339Nano, second.ExpiresAt)
	if err != nil || !expiry.Equal(rig.clock.Now().Add(60*time.Second)) {
		t.Fatalf("expires_at %q (%v)", second.ExpiresAt, err)
	}
	raw, _ := json.Marshal(first)
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(raw, &keys)
	if len(keys) != 4 {
		t.Fatalf("lease wire carries more than identity, lease_id, sequence, expires_at: %s", raw)
	}
}

func TestLeaseStartGateZeroEntitlementRefusesAndChargesNothing(t *testing.T) {
	control, provider, id := autonomousFixture()
	clock := &fakeClock{t: time.Now().UTC()}
	usage := newFakeUsage(clock, 0)
	provider.caps.Available = append(provider.caps.Available, CapabilityBudgetLease)
	rt := &leaseRuntime{rescueRuntime: &rescueRuntime{}}
	loop := NewLiveCreditLeaseLoop(context.Background(), usage, rt, LiveCreditLeaseConfig{}, nil)
	t.Cleanup(loop.Close)
	control.leaseGate = loop
	_, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id)
	if !errors.Is(err, domain.ErrEntitlementExhausted) {
		t.Fatalf("zero entitlement: %v", err)
	}
	if len(provider.calls) != 0 || rt.pushCount() != 0 || len(loop.runs) != 0 {
		t.Fatalf("refused start must send nothing: start=%d push=%d runs=%d", len(provider.calls), rt.pushCount(), len(loop.runs))
	}
	if usage.out[id.BusinessSessionID] != 0 {
		t.Fatal("a refused start holds no lease")
	}
}

func TestLeaseStartGateAcquiresFirstLeaseRightBeforeStart(t *testing.T) {
	control, provider, id := autonomousFixture()
	var events []string
	clock := &fakeClock{t: time.Now().UTC()}
	usage := newFakeUsage(clock, 10*testReserve)
	usage.events = &events
	provider.caps.Available = append(provider.caps.Available, CapabilityBudgetLease)
	rt := &leaseRuntime{rescueRuntime: &rescueRuntime{}, events: &events}
	loop := NewLiveCreditLeaseLoop(context.Background(), usage, rt, LiveCreditLeaseConfig{ClosingReserveMS: testReserve}, nil)
	loop.clock = clock.Now
	loop.sleep = func(ctx context.Context, _ time.Duration) bool { <-ctx.Done(); return false }
	t.Cleanup(loop.Close)
	control.leaseGate = loop
	wrapped := &orderedProvider{autonomousProvider: provider, events: &events}
	control.provider = wrapped
	if _, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id); err != nil {
		t.Fatal(err)
	}
	if strings.Join(events, ",") != "lease,push,start" {
		t.Fatalf("order: %v", events)
	}
	loop.mu.Lock()
	armed := loop.runs[id.BusinessSessionID] != nil
	loop.mu.Unlock()
	if !armed {
		t.Fatal("renewal not armed after the first lease")
	}
	// A retry of the claimed start does not take another lease.
	if _, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id); err != nil || usage.callCount() != 1 {
		t.Fatalf("retry: %v leases=%d", err, usage.callCount())
	}
}

type orderedProvider struct {
	*autonomousProvider
	events *[]string
}

func (p *orderedProvider) RequestExecutionCommand(ctx context.Context, id string, req executioncontract.CommandRequest) (executioncontract.CommandOutcome, bool, error) {
	*p.events = append(*p.events, string(req.Command))
	return p.autonomousProvider.RequestExecutionCommand(ctx, id, req)
}

func TestLeaseStartGateFailsClosedWithoutCapabilityOrUsageService(t *testing.T) {
	control, provider, id := autonomousFixture()
	clock := &fakeClock{t: time.Now().UTC()}
	usage := newFakeUsage(clock, 10*testReserve)
	rt := &leaseRuntime{rescueRuntime: &rescueRuntime{}}
	loop := NewLiveCreditLeaseLoop(context.Background(), usage, rt, LiveCreditLeaseConfig{}, nil)
	t.Cleanup(loop.Close)
	control.leaseGate = loop
	// Runtime without budget.lease.v1: refused, usage-service never asked.
	if _, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id); !errors.Is(err, domain.ErrLiveCreditUnavailable) || usage.callCount() != 0 {
		t.Fatalf("no capability: %v calls=%d", err, usage.callCount())
	}
	// usage-service down: refused (unlike BUDGET_FAIL_OPEN).
	provider.caps.Available = append(provider.caps.Available, CapabilityBudgetLease)
	usage.err = errors.New("connection refused")
	if _, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id); !errors.Is(err, domain.ErrLiveCreditUnavailable) {
		t.Fatalf("usage down: %v", err)
	}
	if len(provider.calls) != 0 || rt.pushCount() != 0 {
		t.Fatal("start or push happened although the lease could not be acquired")
	}
}

func TestLeaseRenewalFailsClosedWhenUsageServiceIsDown(t *testing.T) {
	rig := newLeaseRig(t, 10*testReserve)
	run := rig.run(rig.id)
	rig.drive(run)
	rig.usage.err = errors.New("down")
	rig.clock.Add(45 * time.Second)
	pushes := rig.runtime.pushCount()
	delay, done := rig.loop.step(context.Background(), run)
	if done || delay != rig.loop.cfg.RetryInterval {
		t.Fatalf("renewal failure: %v %v", delay, done)
	}
	if rig.runtime.pushCount() != pushes || len(rig.endCalls(executioncontract.End)) != 0 {
		t.Fatal("a failed renewal must push nothing and must not end the session (the Runtime lease expires by itself)")
	}
}

func TestLeasePushStaleGenerationAndLowerSequence(t *testing.T) {
	rig := newLeaseRig(t, 10*testReserve)
	rig.runtime.pushErr = func(BudgetLeasePush) error {
		return &AIRuntimeHTTPError{StatusCode: 409, Detail: `{"error":{"code":"stale_generation"}}`}
	}
	if _, done := rig.drive(rig.run(rig.id)); !done {
		t.Fatal("stale_generation must stop the loop")
	}
	rig.runtime.pushErr = func(BudgetLeasePush) error {
		return &AIRuntimeHTTPError{StatusCode: 409, Detail: `{"error":{"code":"already_terminal"}}`}
	}
	if _, done := rig.drive(rig.run(rig.id)); !done {
		t.Fatal("already_terminal must stop the loop")
	}
	// A replayed lower sequence is applied=false, not an error.
	rig.runtime.pushErr = nil
	rig.runtime.stored = 99
	run := rig.run(rig.id)
	if delay, done := rig.drive(run); done || delay != 45*time.Second {
		t.Fatalf("applied=false must be harmless: %v %v", delay, done)
	}
}

func TestLeasePushTransientFailureRetriesTheSameLease(t *testing.T) {
	rig := newLeaseRig(t, 10*testReserve)
	failures := 1
	rig.runtime.pushErr = func(BudgetLeasePush) error {
		if failures > 0 {
			failures--
			return errors.New("connection reset")
		}
		return nil
	}
	run := rig.run(rig.id)
	if delay, done := rig.loop.step(context.Background(), run); delay != 0 || done { // renew
		t.Fatal("renew step")
	}
	if delay, _ := rig.loop.step(context.Background(), run); delay != rig.loop.cfg.RetryInterval {
		t.Fatalf("failed push should retry soon: %v", delay)
	}
	rig.drive(run)
	if rig.usage.callCount() != 1 || len(rig.runtime.pushes) != 2 || rig.runtime.pushes[0] != rig.runtime.pushes[1] {
		t.Fatalf("the same lease must be retried, not renewed: leases=%d pushes=%+v", rig.usage.callCount(), rig.runtime.pushes)
	}
}

func TestLeaseExhaustionSendsExactlyOneDeterministicSystemEnd(t *testing.T) {
	rig := newLeaseRig(t, testReserve+45000)
	run := rig.run(rig.id)
	rig.runtime.lose = 1 // the first end response is lost: the retry must reuse the command_id
	rig.drive(run)       // 45 s of paid time above the reserve: the first lease is the last one
	rig.usage.balance -= 30000
	rig.clock.Add(30 * time.Second) // renew margin reached: closing starts instead of a renewal
	rig.drive(run)
	ends := rig.endCalls(executioncontract.End)
	if len(ends) < 2 {
		t.Fatalf("expected a lost response and a retry, got %d end calls", len(ends))
	}
	want := executioncontract.LiveCreditCommandID(rig.id, executioncontract.End)
	for _, e := range ends {
		if e.CommandID != want || e.ActorID != executioncontract.SystemLiveCreditsActor || e.EndReason != executioncontract.ReasonEntitlementExhausted || e.Command != executioncontract.End {
			t.Fatalf("end request: %+v", e)
		}
	}
	if !strings.HasPrefix(want, "lce:") || len(want) != len("lce:")+64 {
		t.Fatalf("command id shape: %s", want)
	}
	if rig.runtime.state.Phase != executioncontract.Closing {
		t.Fatalf("phase %s", rig.runtime.state.Phase)
	}
	// The final lease covers the closing reserve and was pushed to the Runtime.
	last := rig.runtime.pushes[len(rig.runtime.pushes)-1]
	if last.Sequence < 2 {
		t.Fatalf("final lease not pushed: %+v", rig.runtime.pushes)
	}
	rig.usage.mu.Lock()
	finalAsked := false
	for _, c := range rig.usage.calls {
		finalAsked = finalAsked || c.Final
	}
	rig.usage.mu.Unlock()
	if !finalAsked {
		t.Fatal("the final lease was never requested")
	}
	// phase:ending arrives: the loop ends without an emergency_end, and no second end was applied.
	rig.runtime.setPhase(executioncontract.Ending)
	if _, done := rig.loop.step(context.Background(), run); !done {
		t.Fatal("loop must finish once phase:ending is seen")
	}
	if len(rig.endCalls(executioncontract.EmergencyEnd)) != 0 {
		t.Fatal("no emergency_end when ending arrived in time")
	}
	notes := rig.ending.snapshot()
	if len(notes) != 0 && notes[0].Reason != string(executioncontract.ReasonEntitlementExhausted) {
		t.Fatalf("ending reason: %+v", notes)
	}
}

func TestLeaseExhaustedDenialStartsClosingImmediately(t *testing.T) {
	rig := newLeaseRig(t, 10*testReserve)
	run := rig.run(rig.id)
	rig.drive(run)
	rig.usage.balance = testReserve - 1 // nothing above the reserve: a renewal is denied
	rig.clock.Add(45 * time.Second)
	rig.drive(run)
	if n := len(rig.endCalls(executioncontract.End)); n != 1 {
		t.Fatalf("end calls: %d", n)
	}
	rig.drive(run)
	if n := len(rig.endCalls(executioncontract.End)); n != 1 {
		t.Fatalf("a later pass must not end again: %d", n)
	}
}

func TestLeaseClosingOverrunSendsEmergencyEndOnce(t *testing.T) {
	rig := newLeaseRig(t, 10*testReserve)
	run := rig.run(rig.id)
	rig.drive(run)
	rig.usage.balance = testReserve + 1000
	rig.clock.Add(45 * time.Second)
	delay, done := rig.drive(run)
	if done || delay <= 0 || len(rig.endCalls(executioncontract.End)) != 1 {
		t.Fatalf("closing: %v %v ends=%d", delay, done, len(rig.endCalls(executioncontract.End)))
	}
	if len(rig.endCalls(executioncontract.EmergencyEnd)) != 0 {
		t.Fatal("emergency_end before the final lease expired")
	}
	rig.clock.Add(time.Duration(testReserve+1) * time.Millisecond) // the final lease ran out, no phase:ending
	rig.loop.step(context.Background(), run)
	rig.loop.step(context.Background(), run)
	emergencies := rig.endCalls(executioncontract.EmergencyEnd)
	if len(emergencies) != 1 {
		t.Fatalf("emergency_end calls: %d", len(emergencies))
	}
	e := emergencies[0]
	if e.CommandID != executioncontract.LiveCreditCommandID(rig.id, executioncontract.EmergencyEnd) || e.EndReason != executioncontract.ReasonEntitlementExhausted || e.ActorID != executioncontract.SystemLiveCreditsActor {
		t.Fatalf("emergency request: %+v", e)
	}
	if e.CommandID == executioncontract.LiveCreditCommandID(rig.id, executioncontract.End) {
		t.Fatal("end and emergency_end must not share a command_id")
	}
}

func TestLeaseRestartResumesWithoutDoubleEnd(t *testing.T) {
	rig := newLeaseRig(t, 10*testReserve)
	run := rig.run(rig.id)
	rig.drive(run)
	rig.usage.balance = testReserve + 1000
	rig.clock.Add(45 * time.Second)
	rig.drive(run)
	if len(rig.endCalls(executioncontract.End)) != 1 {
		t.Fatal("setup: one end")
	}
	// "Restart": a brand-new loop with no memory, the same durable command rows and usage rows.
	rig.runtime.setStart("start-1")
	fresh := NewLiveCreditLeaseLoop(context.Background(), rig.usage, rig.runtime, LiveCreditLeaseConfig{ClosingReserveMS: testReserve}, nil)
	fresh.clock = rig.clock.Now
	fresh.sleep = func(ctx context.Context, _ time.Duration) bool { <-ctx.Done(); return false }
	fresh.SetCommander(rig.control)
	t.Cleanup(fresh.Close)
	rig.repo.session.ID = "000001"
	if err := fresh.Recover(context.Background(), &fakePager{list: []*domain.AIRuntimeSession{rig.repo.session}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		fresh.mu.Lock()
		armed := fresh.runs[rig.id.BusinessSessionID]
		fresh.mu.Unlock()
		if armed != nil && rig.usage.callCount() >= 4 { // renew, renew, final, then the resumed closing asks again
			break
		}
		select {
		case <-deadline:
			t.Fatalf("resumed loop did not run: calls=%d", rig.usage.callCount())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if n := len(rig.endCalls(executioncontract.End)); n != 1 {
		t.Fatalf("a restart must replay the stored end, not send another: %d", n)
	}
	finals := 0
	for _, c := range rig.usage.calls {
		if c.Final {
			finals++
		}
	}
	if finals < 2 || len(rig.usage.finals) != 1 {
		t.Fatalf("the final lease is requested by a stable key: %d asks, %d distinct leases", finals, len(rig.usage.finals))
	}
}

func TestLeaseConcurrentSessionsOfOneTenantCannotExceedTheBalance(t *testing.T) {
	rig := newLeaseRig(t, testReserve+100000)
	caps := executioncontract.Capabilities{Version: executioncontract.Version, Available: []string{CapabilityBudgetLease}}
	other := rig.id
	other.BusinessSessionID, other.RuntimeSessionID = "business-2", "runtime-2"
	if err := rig.loop.BeforeStart(context.Background(), rig.id, caps); err != nil {
		t.Fatal(err)
	}
	if err := rig.loop.BeforeStart(context.Background(), other, caps); err != nil {
		t.Fatal(err)
	}
	var granted int64
	for _, v := range rig.usage.out {
		granted += v
	}
	if granted > 100000 {
		t.Fatalf("leases %d exceed the %d above the reserve", granted, 100000)
	}
	third := rig.id
	third.BusinessSessionID, third.RuntimeSessionID = "business-3", "runtime-3"
	if err := rig.loop.BeforeStart(context.Background(), third, caps); !errors.Is(err, domain.ErrEntitlementExhausted) {
		t.Fatalf("third session: %v", err)
	}
}

func TestLeaseEnforcementOffChangesNothing(t *testing.T) {
	t.Setenv("LIVE_CREDIT_ENFORCEMENT", "")
	control, provider, id := autonomousFixture()
	var hits int
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer server.Close()
	if control.leaseGate != nil {
		t.Fatal("no gate without enforcement")
	}
	if _, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id); err != nil {
		t.Fatal(err)
	}
	if len(provider.calls) != 1 || hits != 0 {
		t.Fatalf("start must be unchanged and make no extra call: %d %d", len(provider.calls), hits)
	}
}

func TestLeaseMerchantEndCannotCarryAReason(t *testing.T) {
	control, runtime, _, _, id := rescueFixture(t, rescueCaps...)
	req := executioncontract.CommandRequest{Identity: id, CommandID: "x", Command: executioncontract.End, ActorID: "owner-1", EndReason: executioncontract.ReasonEntitlementExhausted}
	if req.ValidEndReason() {
		t.Fatal("merchant actor with a reason must be invalid")
	}
	if _, _, err := control.RequestSystemEnd(context.Background(), id.TenantID, id.BusinessSessionID, "c1", executioncontract.Hold, id.Generation); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("system hold: %v", err)
	}
	outcome, _, err := control.RequestSystemEnd(context.Background(), id.TenantID, id.BusinessSessionID, "c2", executioncontract.End, id.Generation)
	if err != nil || outcome.Status != "applied" || outcome.AppliedEndReason != executioncontract.ReasonEntitlementExhausted || runtime.calls[0].ActorID != executioncontract.SystemLiveCreditsActor {
		t.Fatalf("system end: %+v %v", outcome, err)
	}
}

func TestLeaseUsageClientShapes(t *testing.T) {
	var gotPath, gotSecret string
	var gotBody map[string]any
	status, reply := http.StatusOK, ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotSecret = r.URL.Path, r.Header.Get("X-Livento-Internal-Secret")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	defer server.Close()
	client := NewHTTPLiveCreditClient(server.URL, "s3cret", time.Second)
	id := executioncontract.Identity{TenantID: "t", BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	reply = `{"success":true,"data":{"decision":"granted","available_ms":500000,"lease":{"lease_id":"L1","sequence":3,"granted_ms":60000,"granted_until":"2026-10-03T12:01:00Z","final":false}}}`
	d, err := client.IssueLease(context.Background(), LiveCreditLeaseRequest{Identity: id, RequestKey: "k", Final: true})
	if err != nil || !d.Granted || d.LeaseID != "L1" || d.Sequence != 3 || d.GrantedMS != 60000 || d.AvailableMS != 500000 {
		t.Fatalf("granted: %+v %v", d, err)
	}
	if gotPath != "/internal/v1/live-credits/leases" || gotSecret != "s3cret" || gotBody["final"] != true || gotBody["request_key"] != "k" || gotBody["runtime_session_id"] != "r" {
		t.Fatalf("request: %s %s %v", gotPath, gotSecret, gotBody)
	}
	reply = `{"success":true,"data":{"decision":"denied","reason":"entitlement_exhausted","available_ms":10}}`
	if d, err = client.IssueLease(context.Background(), LiveCreditLeaseRequest{Identity: id, RequestKey: "k"}); err != nil || d.Granted || d.Reason != "entitlement_exhausted" {
		t.Fatalf("denied: %+v %v", d, err)
	}
	status, reply = http.StatusConflict, `{"success":false,"error":{"code":"stale_generation"}}`
	if _, err = client.IssueLease(context.Background(), LiveCreditLeaseRequest{Identity: id, RequestKey: "k"}); !errors.Is(err, ErrLiveCreditStale) {
		t.Fatalf("stale: %v", err)
	}
	status, reply = http.StatusInternalServerError, `{}`
	if _, err = client.IssueLease(context.Background(), LiveCreditLeaseRequest{Identity: id, RequestKey: "k"}); !errors.Is(err, domain.ErrLiveCreditUnavailable) {
		t.Fatalf("500: %v", err)
	}
	if _, err = NewHTTPLiveCreditClient("", "", 0).IssueLease(context.Background(), LiveCreditLeaseRequest{Identity: id, RequestKey: "k"}); !errors.Is(err, domain.ErrLiveCreditUnavailable) {
		t.Fatalf("unconfigured: %v", err)
	}
}

func TestLeaseRuntimeClientWireAndAuthPlanes(t *testing.T) {
	type seen struct {
		path, auth string
		body       map[string]any
	}
	var got []seen
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		got = append(got, seen{r.URL.Path, r.Header.Get("Authorization"), body})
		_, hasReason := body["reason_code"]
		adminOnly := strings.HasSuffix(r.URL.Path, "/budget-lease") || hasReason
		if (adminOnly && r.Header.Get("Authorization") != "Bearer admin") || (!adminOnly && r.Header.Get("Authorization") != "Bearer viewer") {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"detail":"invalid credentials"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/budget-lease") {
			_, _ = io.WriteString(w, `{"lease":{"lease_id":"L","sequence":1,"expires_at":"x","received_at":"y"},"applied":false}`)
			return
		}
		_, _ = io.WriteString(w, `{"outcome":{"status":"applied","end_reason":"entitlement_exhausted"},"replayed":false}`)
	}))
	defer server.Close()
	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: server.URL, ViewerKey: "viewer", AdminKey: "admin"})
	id := executioncontract.Identity{TenantID: "t", BusinessSessionID: "b", RuntimeSessionID: "r", Generation: "g"}
	ack, err := client.PushBudgetLease(context.Background(), "r", BudgetLeasePush{Identity: id, LeaseID: "L", Sequence: 1, ExpiresAt: "2026-10-03T12:00:00Z"})
	if err != nil || ack.Applied || ack.Lease.LeaseID != "L" {
		t.Fatalf("ack: %+v %v", ack, err)
	}
	system := executioncontract.CommandRequest{Identity: id, CommandID: "c", Command: executioncontract.End, ActorID: executioncontract.SystemLiveCreditsActor, RequestedAt: time.Now(), EndReason: executioncontract.ReasonEntitlementExhausted}
	out, _, err := client.RequestExecutionCommand(context.Background(), "r", system)
	if err != nil || out.AppliedEndReason != executioncontract.ReasonEntitlementExhausted {
		t.Fatalf("system end: %+v %v", out, err)
	}
	merchant := system
	merchant.EndReason, merchant.ActorID = "", "owner"
	if _, _, err = client.RequestExecutionCommand(context.Background(), "r", merchant); err != nil {
		t.Fatal(err)
	}
	if got[0].path != "/api/v1/sessions/r/execution/budget-lease" || got[0].auth != "Bearer admin" || got[0].body["lease_id"] != "L" || got[0].body["sequence"] != float64(1) {
		t.Fatalf("lease push: %+v", got[0])
	}
	if got[1].auth != "Bearer admin" || got[1].body["reason_code"] != "entitlement_exhausted" || got[1].body["actor_id"] != "system:live-credits" {
		t.Fatalf("system end: %+v", got[1])
	}
	if _, has := got[2].body["reason_code"]; has || got[2].auth != "Bearer viewer" {
		t.Fatalf("merchant command must keep the viewer plane and carry no reason_code: %+v", got[2])
	}
}

func TestLeaseLoopComputesNoCreditsOrBillableTime(t *testing.T) {
	raw, err := os.ReadFile("live_credit_lease.go")
	if err != nil {
		t.Fatal(err)
	}
	source := strings.ToLower(string(raw))
	for _, banned := range []string{"price", "rate_", "debit", "credit_amount", "billable", "balance -", "balance +"} {
		if strings.Contains(source, banned) {
			t.Fatalf("lease loop must not do billing math (found %q)", banned)
		}
	}
}

// --- review round 2 (P2-2, P2-3, P2-4) -------------------------------------------------------

type fakePager struct {
	mu   sync.Mutex
	list []*domain.AIRuntimeSession
}

func (p *fakePager) set(list []*domain.AIRuntimeSession) {
	p.mu.Lock()
	p.list = list
	p.mu.Unlock()
}

func (p *fakePager) ListActiveRuntimeSessionsAfter(_ context.Context, after string, limit int) ([]*domain.AIRuntimeSession, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []*domain.AIRuntimeSession
	for _, s := range p.list {
		if s.ID > after && len(out) < limit {
			out = append(out, s)
		}
	}
	return out, nil
}

// fleetRuntime answers GetExecution per runtime session id and accepts every lease push.
type fleetRuntime struct {
	mu     sync.Mutex
	states map[string]executioncontract.State
	getErr error
}

func (f *fleetRuntime) GetExecution(_ context.Context, id string) (executioncontract.State, executioncontract.Capabilities, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return executioncontract.State{}, executioncontract.Capabilities{}, f.getErr
	}
	return f.states[id], executioncontract.Capabilities{}, nil
}

func (f *fleetRuntime) PushBudgetLease(context.Context, string, BudgetLeasePush) (BudgetLeaseAck, error) {
	return BudgetLeaseAck{Applied: true}, nil
}

func fleet(n int, phase executioncontract.Phase, started bool) (*fleetRuntime, *fakePager) {
	rt := &fleetRuntime{states: map[string]executioncontract.State{}}
	pager := &fakePager{}
	for i := range n {
		id := executioncontract.Identity{TenantID: "t", BusinessSessionID: fmt.Sprintf("b%05d", i), RuntimeSessionID: fmt.Sprintf("r%05d", i), Generation: "g"}
		state := executioncontract.State{Identity: id, Phase: phase}
		if started {
			state.StartCommandID = "start"
		}
		rt.states[id.RuntimeSessionID] = state
		pager.list = append(pager.list, &domain.AIRuntimeSession{ID: fmt.Sprintf("%06d", i), TenantID: id.TenantID, StreamSessionID: id.BusinessSessionID,
			RuntimeSessionID: id.RuntimeSessionID, Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": "g"}})
	}
	return rt, pager
}

func quietLoop(t *testing.T, rt LeaseRuntime, usage LiveCreditLeaseClient, cfg LiveCreditLeaseConfig) *LiveCreditLeaseLoop {
	t.Helper()
	loop := NewLiveCreditLeaseLoop(context.Background(), usage, rt, cfg, nil)
	loop.sleep = func(ctx context.Context, _ time.Duration) bool { <-ctx.Done(); return false }
	t.Cleanup(loop.Close)
	return loop
}

func TestLeaseRecoveryPaginatesBeyondFiveHundredSessions(t *testing.T) {
	rt, pager := fleet(1234, executioncontract.Selling, true)
	loop := quietLoop(t, rt, newFakeUsage(&fakeClock{t: time.Now()}, 1<<40), LiveCreditLeaseConfig{RecoverPageSize: 100})
	if err := loop.Recover(context.Background(), pager); err != nil {
		t.Fatal(err)
	}
	loop.mu.Lock()
	armed := len(loop.runs)
	loop.mu.Unlock()
	if armed != 1234 {
		t.Fatalf("every active session must be recovered, got %d", armed)
	}
}

func TestLeaseRecoveryClaimedStartStillReadyIsArmedAndUnstartedIsNot(t *testing.T) {
	rt, pager := fleet(2, executioncontract.Ready, true)
	st := rt.states["r00001"]
	st.StartCommandID = "" // never claimed a start
	rt.states["r00001"] = st
	loop := quietLoop(t, rt, newFakeUsage(&fakeClock{t: time.Now()}, 1<<40), LiveCreditLeaseConfig{})
	if err := loop.Recover(context.Background(), pager); err != nil {
		t.Fatal(err)
	}
	loop.mu.Lock()
	defer loop.mu.Unlock()
	if loop.runs["b00000"] == nil || loop.runs["b00001"] != nil {
		t.Fatalf("claimed-start READY must be armed, unstarted must not: %v", loop.runs)
	}
}

func TestLeaseRecoveryRetriesAfterATransientFailureAndRescansPeriodically(t *testing.T) {
	rt, pager := fleet(1, executioncontract.Selling, true)
	rt.getErr = errors.New("runtime unreachable at startup")
	loop := quietLoop(t, rt, newFakeUsage(&fakeClock{t: time.Now()}, 1<<40), LiveCreditLeaseConfig{RetryInterval: time.Second, RecoverInterval: 7 * time.Second})
	var sleeps []time.Duration
	var smu sync.Mutex
	loop.sleep = func(ctx context.Context, d time.Duration) bool {
		if d > 7*time.Second {
			<-ctx.Done() // the per-session renewal waits
			return false
		}
		smu.Lock()
		sleeps = append(sleeps, d)
		n := len(sleeps)
		smu.Unlock()
		if n == 2 { // after two failed scans the Runtime comes back
			rt.mu.Lock()
			rt.getErr = nil
			rt.mu.Unlock()
		}
		time.Sleep(time.Millisecond)
		return ctx.Err() == nil
	}
	loop.RunRecovery(pager)
	waitFor(t, func() bool { loop.mu.Lock(); defer loop.mu.Unlock(); return loop.runs["b00000"] != nil })
	// a session claimed later is picked up by the periodic re-scan
	later, pager2 := fleet(2, executioncontract.Selling, true)
	rt.mu.Lock()
	for k, v := range later.states {
		rt.states[k] = v
	}
	rt.mu.Unlock()
	pager.set(pager2.list)
	waitFor(t, func() bool { loop.mu.Lock(); defer loop.mu.Unlock(); return loop.runs["b00001"] != nil })
	smu.Lock()
	defer smu.Unlock()
	if len(sleeps) < 2 || sleeps[0] != 2*time.Second || sleeps[1] != 4*time.Second {
		t.Fatalf("failed scans must back off (2s, 4s, capped at 7s): %v", sleeps)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestLeaseGateRunsAgainWhenAClaimedStartIsRetriedWithoutALoop(t *testing.T) {
	control, provider, id := autonomousFixture()
	clock := &fakeClock{t: time.Now().UTC()}
	usage := newFakeUsage(clock, 10*testReserve)
	provider.caps.Available = append(provider.caps.Available, CapabilityBudgetLease)
	rt := &leaseRuntime{rescueRuntime: &rescueRuntime{}}
	loop := quietLoop(t, rt, usage, LiveCreditLeaseConfig{ClosingReserveMS: testReserve})
	loop.clock = clock.Now
	control.leaseGate = loop
	start := func() {
		t.Helper()
		if _, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id); err != nil {
			t.Fatal(err)
		}
	}
	start()
	if provider.state.StartCommandID == "" || usage.callCount() != 1 {
		t.Fatal("setup: start claimed after one lease")
	}
	start() // loop alive: no second lease
	if usage.callCount() != 1 {
		t.Fatalf("a live loop must not take another lease: %d", usage.callCount())
	}
	loop.Stop(id.BusinessSessionID) // the loop is gone (restart, early exit); the start is retried
	start()
	if usage.callCount() != 2 {
		t.Fatalf("a retried start without a loop must run the gate: %d", usage.callCount())
	}
}

func TestLeaseUnpushedFirstLeaseDoesNotWedgeTheSession(t *testing.T) {
	rig := newLeaseRig(t, 10*testReserve)
	caps := executioncontract.Capabilities{Version: executioncontract.Version, Available: []string{CapabilityBudgetLease}}
	pushFails := true
	rig.runtime.pushErr = func(BudgetLeasePush) error {
		if pushFails {
			return errors.New("runtime unreachable")
		}
		return nil
	}
	if err := rig.loop.BeforeStart(context.Background(), rig.id, caps); !errors.Is(err, domain.ErrLiveCreditUnavailable) {
		t.Fatalf("push failure must fail the start closed: %v", err)
	}
	if rig.runtime.pushCount() != 2 {
		t.Fatalf("the push is retried once immediately: %d", rig.runtime.pushCount())
	}
	if len(rig.loop.runs) != 0 {
		t.Fatal("an unpushed lease arms nothing")
	}
	rig.clock.Add(61 * time.Second) // the unused lease lapsed; the session never went live
	pushFails = false
	if err := rig.loop.BeforeStart(context.Background(), rig.id, caps); err != nil {
		t.Fatalf("a retry after expiry must get a fresh lease: %v", err)
	}
	// the faithful usage-service denies a lapsed lease once the session has live evidence
	rig.usage.started = true
	other := rig.id
	other.BusinessSessionID, other.RuntimeSessionID = "business-9", "runtime-9"
	if err := rig.loop.BeforeStart(context.Background(), other, caps); err != nil {
		t.Fatal(err)
	}
	rig.clock.Add(61 * time.Second)
	rig.loop.Stop(other.BusinessSessionID)
	if err := rig.loop.BeforeStart(context.Background(), other, caps); !errors.Is(err, domain.ErrLiveCreditUnavailable) {
		t.Fatalf("a started session's lapsed lease stays denied: %v", err)
	}
}

func TestLeaseShortFirstLeaseRefusesTheStart(t *testing.T) {
	rig := newLeaseRig(t, testReserve+1000) // one second above the reserve
	caps := executioncontract.Capabilities{Version: executioncontract.Version, Available: []string{CapabilityBudgetLease}}
	if err := rig.loop.BeforeStart(context.Background(), rig.id, caps); !errors.Is(err, domain.ErrEntitlementExhausted) {
		t.Fatalf("a sliver of paid time must not start a session: %v", err)
	}
	if rig.runtime.pushCount() != 0 || len(rig.loop.runs) != 0 {
		t.Fatal("nothing is pushed or armed for a refused start")
	}
}

func TestLeaseSystemEndIsNeverSentBeforeTheSessionIsLive(t *testing.T) {
	rig := newLeaseRig(t, testReserve+20000)
	rig.runtime.rejectEndBeforeLive = true
	rig.runtime.state.Phase = executioncontract.Ready // start claimed, not live yet
	rig.runtime.setStart("start-1")
	run := rig.run(rig.id)
	rig.drive(run) // the lease in hand is the last one
	rig.clock.Add(10 * time.Second)
	for range 3 {
		if delay, done := rig.loop.step(context.Background(), run); done || delay != rig.loop.cfg.RetryInterval {
			t.Fatalf("closing must wait for the session to be live: %v %v", delay, done)
		}
	}
	if n := len(rig.endCalls(executioncontract.End)); n != 0 {
		t.Fatalf("READY-time end calls: %d", n)
	}
	rig.runtime.setPhase(executioncontract.Selling) // now live
	rig.drive(run)
	ends := rig.endCalls(executioncontract.End)
	if len(ends) != 1 || ends[0].CommandID != executioncontract.LiveCreditCommandID(rig.id, executioncontract.End) {
		t.Fatalf("exactly one end with the canonical id once live: %+v", ends)
	}
	if rig.runtime.state.Phase != executioncontract.Closing {
		t.Fatalf("phase %s", rig.runtime.state.Phase)
	}
}

func TestLeaseNeverStartedReadySessionDisarmsInsteadOfEnding(t *testing.T) {
	rig := newLeaseRig(t, testReserve+20000)
	rig.runtime.rejectEndBeforeLive = true
	rig.runtime.state.Phase = executioncontract.Ready // no start claimed
	run := rig.run(rig.id)
	rig.drive(run)
	rig.clock.Add(10 * time.Second)
	if _, done := rig.loop.step(context.Background(), run); !done {
		t.Fatal("an unstarted session must release the loop")
	}
	if len(rig.endCalls(executioncontract.End)) != 0 {
		t.Fatal("no end for a session that never started")
	}
}

func TestLeaseARejectedStoredSystemEndDoesNotBlockALaterValidOne(t *testing.T) {
	rig := newLeaseRig(t, testReserve+20000)
	rig.runtime.rejectEndBeforeLive = true
	rig.runtime.state.Phase = executioncontract.Ready
	rig.runtime.setStart("start-1")
	canonical := executioncontract.LiveCreditCommandID(rig.id, executioncontract.End)
	// an earlier attempt (older build, race) sent the canonical end too early: durably rejected
	out, _, err := rig.control.RequestSystemEnd(context.Background(), rig.id.TenantID, rig.id.BusinessSessionID, canonical, executioncontract.End, rig.id.Generation)
	if err != nil || out.Status != "rejected" || out.ReasonCode != executioncontract.ReasonInvalidLifecycleState {
		t.Fatalf("setup: %+v %v", out, err)
	}
	rig.runtime.setPhase(executioncontract.Selling)
	run := rig.run(rig.id)
	rig.drive(run)
	rig.clock.Add(10 * time.Second)
	rig.drive(run)
	applied := 0
	rig.runtime.mu.Lock()
	for _, o := range rig.runtime.outcomes {
		if o.Command == executioncontract.End && o.Status == "applied" {
			applied++
		}
	}
	rig.runtime.mu.Unlock()
	if applied != 1 || rig.runtime.state.Phase != executioncontract.Closing {
		t.Fatalf("exactly one successful end is expected: applied=%d phase=%s", applied, rig.runtime.state.Phase)
	}
	retried := len(rig.endCalls(executioncontract.End))
	rig.drive(run) // a later pass (and a restart) reuse the same attempt id: no further end
	if len(rig.endCalls(executioncontract.End)) != retried {
		t.Fatal("a true retry must not send another end")
	}
	if executioncontract.LiveCreditCommandIDAttempt(rig.id, executioncontract.End, 1) == canonical {
		t.Fatal("the attempt id must differ from the canonical id")
	}
}

// --- review round 3 (LOW-1, LOW-3, LOW-4, LOW-5) -----------------------------------------------

func TestLeaseClosingWaitReleasesTheLoopWhenTheLeaseLapsesBeforeLive(t *testing.T) {
	rig := newLeaseRig(t, testReserve+20000)
	rig.runtime.rejectEndBeforeLive = true
	rig.runtime.state.Phase = executioncontract.Ready
	rig.runtime.setStart("start-1") // claimed, slow to go live
	run := rig.run(rig.id)
	rig.drive(run) // first (and last) lease: 20 s
	rig.clock.Add(10 * time.Second)
	if delay, done := rig.loop.step(context.Background(), run); done || delay != rig.loop.cfg.RetryInterval {
		t.Fatalf("closing waits while the lease still runs: %v %v", delay, done)
	}
	rig.clock.Add(15 * time.Second) // the Runtime lease lapsed, still not live
	if _, done := rig.loop.step(context.Background(), run); !done {
		t.Fatal("a lapsed lease before live must release the loop, not enter closing")
	}
	if n := len(rig.endCalls(executioncontract.End)) + len(rig.endCalls(executioncontract.EmergencyEnd)); n != 0 {
		t.Fatalf("nothing to end before live: %d", n)
	}
}

func TestLeaseNeverStartedReadySessionStopsRenewingAfterTheGrace(t *testing.T) {
	rig := newLeaseRig(t, 100*testReserve)
	rig.runtime.state.Phase = executioncontract.Ready // no start is ever claimed
	run := rig.run(rig.id)
	done := false
	for i := 0; i < 100 && !done; i++ { // 1000 s of clock in 10 s ticks
		_, done = rig.loop.step(context.Background(), run)
		rig.clock.Add(10 * time.Second)
	}
	if !done {
		t.Fatal("the loop must release a session that never starts")
	}
	if calls := rig.usage.callCount(); calls > 3 || rig.runtime.pushCount() > 3 {
		t.Fatalf("renewals must stop after the grace: usage=%d push=%d", calls, rig.runtime.pushCount())
	}
}

func TestLeaseClaimedStartThatNeverGoesLiveIsBoundedByPreLiveMax(t *testing.T) {
	rig := newLeaseRig(t, 100*testReserve)
	rig.runtime.state.Phase = executioncontract.Ready
	rig.runtime.setStart("start-1")
	run := rig.run(rig.id)
	done := false
	for i := 0; i < 200 && !done; i++ { // 2000 s
		_, done = rig.loop.step(context.Background(), run)
		rig.clock.Add(10 * time.Second)
	}
	if !done || rig.usage.callCount() > 16 {
		t.Fatalf("a claimed start is released after PreLiveMax (10 min): done=%v usage=%d", done, rig.usage.callCount())
	}
}

func TestLeaseConcurrentBeforeStartTakesExactlyOneLease(t *testing.T) {
	rig := newLeaseRig(t, 10*testReserve)
	rig.usage.delay = 30 * time.Millisecond
	caps := executioncontract.Capabilities{Version: executioncontract.Version, Available: []string{CapabilityBudgetLease}}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- rig.loop.BeforeStart(context.Background(), rig.id, caps)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if rig.usage.callCount() != 1 || rig.runtime.pushCount() != 1 {
		t.Fatalf("one lease for one identity: usage=%d push=%d", rig.usage.callCount(), rig.runtime.pushCount())
	}
}

func TestLeaseSystemEndAttemptsAreCappedAcrossRestarts(t *testing.T) {
	rig := newLeaseRig(t, testReserve+20000)
	rig.runtime.rejectEndAlways = true
	run := rig.run(rig.id)
	rig.drive(run)
	rig.clock.Add(10 * time.Second)
	for range 5 {
		rig.loop.step(context.Background(), run)
	}
	distinct := func() int {
		rig.repo.mu.Lock()
		defer rig.repo.mu.Unlock()
		n := 0
		for _, rec := range rig.repo.records {
			if rec.Request.Command == executioncontract.End {
				n++
			}
		}
		return n
	}
	if n := distinct(); n != maxSystemEndAttempts {
		t.Fatalf("durable end rows must stop at the cap: %d", n)
	}
	// "restart": a fresh run with no attempt memory replays the stored rows and creates no more
	fresh := rig.run(rig.id)
	fresh.haveLease, fresh.lastUntil, fresh.closing = true, rig.clock.Now().Add(time.Minute), true
	for range 5 {
		rig.loop.step(context.Background(), fresh)
	}
	if n := distinct(); n != maxSystemEndAttempts {
		t.Fatalf("a restart must not create more rows: %d", n)
	}
}
