package usecase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// P0-FB-019 step 3: reconciled_at is stamped only after the business row is READ back and equals the
// record's outcome; a crash, an outage, a 409 or a no-op callback can never produce a false reconciled.

type convBusiness struct {
	mu     sync.Mutex
	status map[string]string
	err    error
}

func (b *convBusiness) GetStreamStatus(_ context.Context, tenantID, sessionID string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return "", b.err
	}
	return b.status[tenantID+"|"+sessionID], nil
}

func (b *convBusiness) set(tenantID, sessionID, status string) {
	b.mu.Lock()
	b.status[tenantID+"|"+sessionID] = status
	b.mu.Unlock()
}

// convNotifier simulates stream-service: it applies the outcome unless the row is already terminal (409).
type convNotifier struct {
	mu       sync.Mutex
	business *convBusiness
	err      error
	noop     bool // answers 200 without changing anything
	calls    []StreamTerminalNotification
}

func (n *convNotifier) ConvergeTerminal(_ context.Context, req StreamTerminalNotification) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, req)
	if n.err != nil {
		return n.err
	}
	if n.noop {
		return nil
	}
	current, _ := n.business.GetStreamStatus(context.Background(), req.TenantID, req.StreamSessionID)
	want := strings.ToLower(string(req.BusinessOutcome))
	switch current {
	case want:
		return nil
	case "ended", "failed", "canceled":
		return fmt.Errorf("%w: HTTP 409", ErrStreamCallbackRejected)
	}
	n.business.set(req.TenantID, req.StreamSessionID, want)
	return nil
}

func (n *convNotifier) count() int { n.mu.Lock(); defer n.mu.Unlock(); return len(n.calls) }

// convStore is the supervisor terminal fake whose reconciled mark also lands on the stored record.
type convStore struct{ *supTerminals }

func (s convStore) MarkTerminalReconciled(ctx context.Context, tenantID, sessionID, generation string, at time.Time) error {
	if err := s.supTerminals.MarkTerminalReconciled(ctx, tenantID, sessionID, generation, at); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.records[tkey(tenantID, sessionID, generation)]; rec != nil && rec.ReconciledAt == nil {
		rec.ReconciledAt = &at
	}
	return nil
}

func (s convStore) reconciledAt(id executioncontract.Identity) *time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.records[tkey(id.TenantID, id.BusinessSessionID, id.Generation)].ReconciledAt
}

func convRecord(id executioncontract.Identity, outcome executioncontract.BusinessOutcome, reason executioncontract.ReasonCode) domain.StoredTerminal {
	at := time.Date(2026, 10, 5, 10, 0, 0, 0, time.UTC)
	rec := executioncontract.TerminalRecord{Identity: id, TerminalPhase: executioncontract.Ended, ReasonCode: reason, BusinessOutcome: outcome,
		Source: executioncontract.SourceRuntime, TerminalAt: at, RecordedAt: at, Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending}}
	if outcome == executioncontract.OutcomeFailed {
		class := executioncontract.FailureRuntimeLost
		rec.TerminalPhase, rec.FailureClass = executioncontract.Failed, &class
	}
	return domain.StoredTerminal{TerminalRecord: rec.Seal(), ReceivedAt: at}
}

// convMapping is the stream's current runtime mapping.
type convMapping struct{ id executioncontract.Identity }

func (m convMapping) GetRuntimeSession(context.Context, string, string) (*domain.AIRuntimeSession, error) {
	return &domain.AIRuntimeSession{ID: "00000000-0000-0000-0000-000000000001", TenantID: m.id.TenantID, StreamSessionID: m.id.BusinessSessionID,
		RuntimeSessionID: m.id.RuntimeSessionID, Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": m.id.Generation}}, nil
}

var supIdentity = executioncontract.Identity{TenantID: supTenant, BusinessSessionID: supStream, RuntimeSessionID: supRuntime, Generation: supGen}

func newConverger(t *testing.T, business *convBusiness, notifier StreamTerminalNotifier, store domain.TerminalReconciler) *TerminalConverger {
	return newConvergerAt(t, business, notifier, store, supIdentity)
}

func newConvergerAt(t *testing.T, business *convBusiness, notifier StreamTerminalNotifier, store domain.TerminalReconciler, current executioncontract.Identity) *TerminalConverger {
	t.Helper()
	c, err := NewTerminalConverger(notifier, business, convMapping{current}, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConvergeStampsReconciledOnlyWhenTheBusinessRowMatches(t *testing.T) {
	id := executioncontract.Identity{TenantID: supTenant, BusinessSessionID: supStream, RuntimeSessionID: supRuntime, Generation: supGen}
	cases := []struct {
		name     string
		outcome  executioncontract.BusinessOutcome
		reason   executioncontract.ReasonCode
		business string
		notifier func(*convNotifier)
		want     ConvergenceResult
		wantErr  bool
		wantMark bool
		final    string
	}{
		{"normal end converges", executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd, "ending", nil, ConvergenceDone, false, true, "ended"},
		{"emergency end converges to ENDED not FAILED", executioncontract.OutcomeEnded, executioncontract.ReasonMerchantEmergencyEnd, "ending", nil, ConvergenceDone, false, true, "ended"},
		{"pre-live cancel converges to CANCELED", executioncontract.OutcomeCanceled, executioncontract.ReasonPreLiveCancel, "ending", nil, ConvergenceDone, false, true, "canceled"},
		{"failure converges to FAILED", executioncontract.OutcomeFailed, executioncontract.ReasonExecutionFailed, "live", nil, ConvergenceDone, false, true, "failed"},
		{"row already matches (409 replay)", executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd, "ended", nil, ConvergenceDone, false, true, "ended"},
		{"late success cannot erase FAILED", executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd, "failed", nil, ConvergenceDiverged, false, false, "failed"},
		{"late failure cannot rewrite ENDED", executioncontract.OutcomeFailed, executioncontract.ReasonExecutionFailed, "ended", nil, ConvergenceDiverged, false, false, "ended"},
		{"callback answered 200 but changed nothing", executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd, "live", func(n *convNotifier) { n.noop = true }, ConvergencePending, false, false, "live"},
		{"stream-service outage", executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd, "ending", func(n *convNotifier) { n.err = errors.New("connection refused") }, ConvergencePending, true, false, "ending"},
		{"callback rejected and row not terminal", executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd, "preparing", func(n *convNotifier) { n.err = fmt.Errorf("%w: HTTP 409", ErrStreamCallbackRejected) }, ConvergencePending, false, false, "preparing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			business := &convBusiness{status: map[string]string{}}
			business.set(id.TenantID, id.BusinessSessionID, tc.business)
			notifier := &convNotifier{business: business}
			if tc.notifier != nil {
				tc.notifier(notifier)
			}
			terminals := newSupTerminals()
			store := convStore{terminals}
			rec := convRecord(id, tc.outcome, tc.reason)
			terminals.records[tkey(supTenant, supStream, supGen)] = &rec
			got, err := newConverger(t, business, notifier, store).Converge(context.Background(), rec)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("got %s err=%v", got, err)
			}
			if marked := store.reconciledAt(id) != nil; marked != tc.wantMark {
				t.Fatalf("reconciled_at set=%v, want %v", marked, tc.wantMark)
			}
			if status, _ := business.GetStreamStatus(context.Background(), id.TenantID, id.BusinessSessionID); status != tc.final {
				t.Fatalf("business status %s, want %s", status, tc.final)
			}
		})
	}
}

func TestConvergeNeverMarksWhenTheBusinessReadFails(t *testing.T) {
	id := executioncontract.Identity{TenantID: supTenant, BusinessSessionID: supStream, RuntimeSessionID: supRuntime, Generation: supGen}
	business := &convBusiness{status: map[string]string{}, err: errors.New("db down")}
	terminals := newSupTerminals()
	rec := convRecord(id, executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd)
	terminals.records[tkey(supTenant, supStream, supGen)] = &rec
	store := convStore{terminals}
	got, err := newConverger(t, business, &convNotifier{business: business, noop: true}, store).Converge(context.Background(), rec)
	if err == nil || got != ConvergencePending || store.reconciledAt(id) != nil {
		t.Fatalf("got %s err=%v", got, err)
	}
}

func TestConvergeSkipsARecordThatIsAlreadyReconciled(t *testing.T) {
	id := executioncontract.Identity{TenantID: supTenant, BusinessSessionID: supStream, RuntimeSessionID: supRuntime, Generation: supGen}
	business := &convBusiness{status: map[string]string{}}
	notifier := &convNotifier{business: business}
	rec := convRecord(id, executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd)
	at := time.Now()
	rec.ReconciledAt = &at
	got, err := newConverger(t, business, notifier, newSupTerminals()).Converge(context.Background(), rec)
	if err != nil || got != ConvergenceAlready || notifier.count() != 0 {
		t.Fatalf("got %s err=%v calls=%d", got, err, notifier.count())
	}
	var nilConverger *TerminalConverger // flag off
	if got, err := nilConverger.Converge(context.Background(), rec); err != nil || got != ConvergenceSkipped {
		t.Fatalf("nil converger: %s %v", got, err)
	}
}

// Crash after the terminal persist, before the business update: the scan converges it once, survives an
// outage with backoff, and a reconciled record is never touched again.
func TestConvergenceScanFinishesACrashedTerminalExactlyOnce(t *testing.T) {
	r := newSupRig(t)
	session := r.sessions.sessions[supStream]
	session.Status = domain.AIRuntimeSessionStatusStopped
	business := &convBusiness{status: map[string]string{}}
	business.set(supTenant, supStream, "ending")
	notifier := &convNotifier{business: business, err: errors.New("stream-service restarting")}
	store := convStore{r.terminals}
	rec := convRecord(r.id, executioncontract.OutcomeEnded, executioncontract.ReasonMerchantEmergencyEnd)
	r.terminals.records[tkey(supTenant, supStream, supGen)] = &rec
	r.deps.Terminals = store
	// No supervisor at all: the scanner stands alone (LIVENTO_FAILURE_SUPERVISOR_ENABLED may be off).
	scanner, err := NewConvergenceScanner(ConvergenceScannerConfig{ReadTimeout: time.Second, BackoffBase: 5 * time.Second, BackoffCap: time.Minute, Clock: r.clock.now},
		&cleanupPage{session: session}, store, newConverger(t, business, notifier, store))
	if err != nil {
		t.Fatal(err)
	}
	scan := func() {
		t.Helper()
		for i := 0; i < 2; i++ { // the page fake yields the row on every second call
			if err := scanner.Scan(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
	scan()
	if store.reconciledAt(r.id) != nil || notifier.count() != 1 {
		t.Fatalf("outage: reconciled=%v calls=%d", store.reconciledAt(r.id), notifier.count())
	}
	scan() // still inside the backoff: no hammering
	if notifier.count() != 1 {
		t.Fatalf("retried inside the backoff: %d", notifier.count())
	}
	notifier.mu.Lock()
	notifier.err = nil
	notifier.mu.Unlock()
	r.clock.advance(2 * time.Minute)
	scan()
	if store.reconciledAt(r.id) == nil {
		t.Fatal("recovered stream-service must converge the crashed terminal")
	}
	if status, _ := business.GetStreamStatus(context.Background(), supTenant, supStream); status != "ended" {
		t.Fatalf("business status %s", status)
	}
	calls := notifier.count()
	scan()
	if notifier.count() != calls {
		t.Fatal("a reconciled record must not be converged again")
	}
}

// The 020 notify step stamps reconciled_at only when the business row really is FAILED.
func TestSupervisorNotifyStepReconcilesOnlyAMatchingBusinessRow(t *testing.T) {
	for _, tc := range []struct {
		name       string
		business   string
		wantMarked bool
	}{
		{"live stream converges to FAILED", "live", true},
		{"stream already ENDED stays ENDED and stays unreconciled", "ended", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSupRig(t)
			business := &convBusiness{status: map[string]string{}}
			business.set(supTenant, supStream, tc.business)
			store := convStore{r.terminals}
			r.deps.Terminals = store
			r.deps.Converger = newConverger(t, business, &convNotifier{business: business}, store)
			r.build()
			r.unreachable()
			r.scan()
			r.clock.advance(91 * time.Second)
			r.scan()
			rec := r.record()
			if rec == nil || r.notifier.n() != 1 {
				t.Fatalf("record=%v callbacks=%d", rec, r.notifier.n())
			}
			if (store.reconciledAt(r.id) != nil) != tc.wantMarked {
				t.Fatalf("reconciled_at set=%v, want %v", store.reconciledAt(r.id) != nil, tc.wantMarked)
			}
			if r.sessions.meta(supStream, executioncontract.MetaFailedNotified) == nil {
				t.Fatal("the notify step must still complete (a diverged row is final)")
			}
		})
	}
}

// G1 stored unreconciled, the mapping advanced to G2 which then ended: a replay of G1 must not be stamped
// from G2 business status (stale generation), and stream-service is not even asked.
func TestConvergeNeverStampsAStaleGenerationFromTheNewerExecutionStatus(t *testing.T) {
	g1 := supIdentity
	g2 := supIdentity
	g2.Generation, g2.RuntimeSessionID = "gen-2", "rt-2"
	business := &convBusiness{status: map[string]string{}}
	business.set(supTenant, supStream, "ended") // G2 ended
	notifier := &convNotifier{business: business, err: fmt.Errorf("%w: HTTP 409", ErrStreamCallbackRejected)}
	terminals := newSupTerminals()
	store := convStore{terminals}
	rec := convRecord(g1, executioncontract.OutcomeEnded, executioncontract.ReasonNormalEnd)
	terminals.records[tkey(supTenant, supStream, supGen)] = &rec
	got, err := newConvergerAt(t, business, notifier, store, g2).Converge(context.Background(), rec)
	if err != nil || got != ConvergenceStale || store.reconciledAt(g1) != nil || notifier.count() != 0 {
		t.Fatalf("got %s err=%v reconciled=%v callbacks=%d", got, err, store.reconciledAt(g1), notifier.count())
	}
	// The mapping moving on between the callback and the stamp is caught by the second identity check.
	racing := &movingMapping{first: g1, then: g2}
	c, _ := NewTerminalConverger(&convNotifier{business: business}, business, racing, store, nil)
	if got, err := c.Converge(context.Background(), rec); err != nil || got != ConvergenceStale || store.reconciledAt(g1) != nil {
		t.Fatalf("race: got %s err=%v reconciled=%v", got, err, store.reconciledAt(g1))
	}
}

// movingMapping answers the first read with one execution and every later read with another.
type movingMapping struct {
	mu          sync.Mutex
	first, then executioncontract.Identity
	reads       int
}

func (m *movingMapping) GetRuntimeSession(ctx context.Context, tenant, session string) (*domain.AIRuntimeSession, error) {
	m.mu.Lock()
	m.reads++
	id := m.then
	if m.reads == 1 {
		id = m.first
	}
	m.mu.Unlock()
	return convMapping{id}.GetRuntimeSession(ctx, tenant, session)
}
