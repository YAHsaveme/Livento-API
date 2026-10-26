package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

const (
	tenantA       = "11111111-1111-4111-8111-111111111111"
	secondSubject = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

type creditEvent struct{ command, operator, event string }

// memCreditRepo is an in-memory model of the Postgres state machine (same rules, same errors).
type memCreditRepo struct {
	stubRepository
	cmu       sync.Mutex
	commands  map[string]*creditCommand
	events    []creditEvent
	missing   map[string]bool // tenants that do not exist
	beginErr  error
	finishErr error
	stale     map[string]bool // dispatching commands old enough to reconcile
}

func newMemCreditRepo() *memCreditRepo {
	return &memCreditRepo{commands: map[string]*creditCommand{}, missing: map[string]bool{}, stale: map[string]bool{}}
}

func (m *memCreditRepo) CreateCreditCommand(_ context.Context, tenantID string, amountMS int64, reason, operator string) (creditCommand, bool, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	if m.missing[tenantID] {
		return creditCommand{}, false, errTenantNotFound
	}
	for _, c := range m.commands {
		if c.TenantID == tenantID && (c.Status == cmdDraft || c.Status == cmdDispatching || c.Status == cmdPendingReconc) {
			return *c, false, nil
		}
	}
	id := uuid.NewString()
	c := &creditCommand{ID: id, TenantID: tenantID, AmountMS: amountMS, Minutes: amountMS / 60000, Reason: reason, Status: cmdDraft,
		CreatedBy: operator, CreatedAt: time.Now(), UpdatedAt: time.Now(), GrantKey: "admin:" + id}
	m.commands[id] = c
	m.events = append(m.events, creditEvent{id, operator, "created"})
	return *c, true, nil
}

func (m *memCreditRepo) GetCreditCommand(_ context.Context, id string) (creditCommand, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	c, ok := m.commands[id]
	if !ok {
		return creditCommand{}, errCommandNotFound
	}
	return *c, nil
}

func (m *memCreditRepo) ListCreditCommands(_ context.Context, tenantID, status string, _ int) ([]creditCommand, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	out := []creditCommand{}
	for _, c := range m.commands {
		if (tenantID == "" || c.TenantID == tenantID) && (status == "" || c.Status == status) {
			out = append(out, *c)
		}
	}
	return out, nil
}

func (m *memCreditRepo) transition(id, operator, event string, allowed []string, to string) (creditCommand, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	if m.beginErr != nil {
		return creditCommand{}, m.beginErr
	}
	c, ok := m.commands[id]
	if !ok {
		return creditCommand{}, errCommandNotFound
	}
	good := false
	for _, s := range allowed {
		good = good || c.Status == s
	}
	if event == "reconcile_requested" && c.Status == cmdDispatching && !m.stale[id] {
		good = false // a dispatch that may still be in flight is not reconcilable
	}
	if !good {
		return *c, errCommandState
	}
	if to != "" {
		c.Status = to
	}
	m.events = append(m.events, creditEvent{id, operator, event})
	return *c, nil
}

func (m *memCreditRepo) BeginDispatch(_ context.Context, id, operator string) (creditCommand, error) {
	return m.transition(id, operator, "dispatch_requested", []string{cmdDraft}, cmdDispatching)
}

func (m *memCreditRepo) BeginReconcile(_ context.Context, id, operator string) (creditCommand, error) {
	return m.transition(id, operator, "reconcile_requested", []string{cmdDispatching, cmdPendingReconc}, "")
}

func (m *memCreditRepo) FinishCreditCommand(_ context.Context, id, operator, status, event string, httpStatus int, _ string) error {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	if m.finishErr != nil {
		return m.finishErr
	}
	c := m.commands[id]
	if c.Status != cmdDispatching && c.Status != cmdPendingReconc {
		return errCommandState // a resolved command is never overwritten
	}
	if status == cmdRejected {
		if c.Status != cmdDispatching {
			return errCommandState
		}
		for _, e := range m.events {
			if e.command == id && e.event == "reconcile_requested" {
				return errCommandState // once reconciled, the first attempt may have committed
			}
		}
	}
	c.Status = status
	if httpStatus > 0 {
		c.LastHTTPStatus = &httpStatus
	}
	m.events = append(m.events, creditEvent{id, operator, event})
	return nil
}

func (m *memCreditRepo) eventsFor(id string) []creditEvent {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	out := []creditEvent{}
	for _, e := range m.events {
		if e.command == id {
			out = append(out, e)
		}
	}
	return out
}

// fakeUsage models usage-service: idempotent by key, scriptable answers.
type fakeUsage struct {
	mu       sync.Mutex
	requests []grantRequest
	answers  []usageAnswer // consumed in order; empty = 200 not replayed
	ledger   map[string]int64
	onGrant  func() // runs inside Grant (to interleave another admin's action)
	summary  creditSummary
	sumErr   error
}

type usageAnswer struct {
	status   int
	err      error
	commit   bool // the ledger commits even though the caller sees an error
	replayed bool
}

func (u *fakeUsage) Grant(_ context.Context, r grantRequest) (int, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.requests = append(u.requests, r)
	if u.onGrant != nil {
		u.onGrant()
	}
	if u.ledger == nil {
		u.ledger = map[string]int64{}
	}
	a := usageAnswer{status: 200}
	if len(u.answers) > 0 {
		a, u.answers = u.answers[0], u.answers[1:]
	}
	_, already := u.ledger[r.Key]
	if (a.status == 200 || a.commit) && !already {
		u.ledger[r.Key] = r.AmountMS
	}
	return a.status, a.replayed || (already && a.status == 200), a.err
}

func (u *fakeUsage) TenantSummary(context.Context, string) (creditSummary, error) {
	return u.summary, u.sumErr
}

func creditHandler(t *testing.T) (*handler, *memCreditRepo, *fakeUsage, adminConfig) {
	t.Helper()
	c := testConfig()
	c.Subjects[secondSubject] = true
	c.CreditEnabled = true
	c.MaxGrantMinutes = 600
	repo := newMemCreditRepo()
	usage := &fakeUsage{}
	h := newHandler(c, repo, time.Now)
	h.granter = usage
	return h, repo, usage, c
}

func send(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func tokenFor(t *testing.T, c adminConfig, subject string) string {
	t.Helper()
	return subjectToken(t, c, subject)
}

func createBody(tenant string, minutes int, reason string) string {
	return `{"tenant_id":"` + tenant + `","minutes":` + strconv.Itoa(minutes) + `,"reason":"` + reason + `"}`
}

func createCommandVia(t *testing.T, h *handler, c adminConfig, subject, tenant string, minutes int) creditCommand {
	t.Helper()
	w := send(h, "POST", creditPrefix, tokenFor(t, c, subject), createBody(tenant, minutes, "tester onboarding"))
	if w.Code != 201 && w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	return decodeCommand(t, w)
}

func decodeCommand(t *testing.T, w *httptest.ResponseRecorder) creditCommand {
	t.Helper()
	var out struct {
		Command creditCommand `json:"command"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", w.Body, err)
	}
	return out.Command
}

func TestCreditRoutesAreOffByDefaultAndForMerchants(t *testing.T) {
	c := testConfig() // CreditEnabled false
	repo := newMemCreditRepo()
	h := newHandler(c, repo, time.Now)
	h.granter = &fakeUsage{}
	if w := send(h, "POST", creditPrefix, adminToken(t, c), createBody(tenantA, 10, "reason ok")); w.Code != 404 {
		t.Fatalf("flag off must be 404, got %d", w.Code)
	}
	c.CreditEnabled = true
	h = newHandler(c, repo, time.Now)
	h.granter = &fakeUsage{}
	if w := send(h, "POST", creditPrefix, merchantToken(t, c, "owner"), createBody(tenantA, 10, "reason ok")); w.Code != 403 {
		t.Fatalf("a merchant token is refused: %d", w.Code)
	}
	if w := request(h, "POST", creditPrefix, ""); w.Code != 401 && w.Code != 403 {
		t.Fatalf("no token is refused: %d", w.Code)
	}
	if len(repo.commands) != 0 {
		t.Fatal("nothing was created")
	}
}

func TestCreateCommandValidatesAndReusesTheOpenCommandOfATenant(t *testing.T) {
	h, repo, _, c := creditHandler(t)
	tok := tokenFor(t, c, operatorSubject)
	for name, body := range map[string]string{
		"over the cap":     createBody(tenantA, 601, "reason ok"),
		"zero minutes":     createBody(tenantA, 0, "reason ok"),
		"short reason":     createBody(tenantA, 10, "no"),
		"bad tenant":       createBody("not-a-uuid", 10, "reason ok"),
		"unknown field":    `{"tenant_id":"` + tenantA + `","minutes":10,"reason":"reason ok","actor":"x"}`,
		"trailing garbage": createBody(tenantA, 10, "reason ok") + `{}`,
	} {
		if w := send(h, "POST", creditPrefix, tok, body); w.Code != 400 {
			t.Fatalf("%s must be 400, got %d %s", name, w.Code, w.Body)
		}
	}
	if len(repo.commands) != 0 {
		t.Fatal("invalid input creates nothing")
	}
	first := createCommandVia(t, h, c, operatorSubject, tenantA, 10)
	if first.Status != cmdDraft || first.AmountMS != 600_000 || first.GrantKey != "admin:"+first.ID || first.CreatedBy != operatorSubject {
		t.Fatalf("%+v", first)
	}
	w := send(h, "POST", creditPrefix, tokenFor(t, c, secondSubject), createBody(tenantA, 99, "another admin, same tenant"))
	again := decodeCommand(t, w)
	if w.Code != 200 || again.ID != first.ID || again.AmountMS != 600_000 {
		t.Fatalf("reopening (even by another admin) returns the same open command and key: %d %+v", w.Code, again)
	}
	repo.missing[strings.ToLower("22222222-2222-4222-8222-222222222222")] = true
	if w := send(h, "POST", creditPrefix, tok, createBody("22222222-2222-4222-8222-222222222222", 5, "no such tenant")); w.Code != 404 {
		t.Fatalf("an unknown tenant is 404: %d", w.Code)
	}
}

func TestDispatchSendsTheImmutablePayloadOnceAndRefusesARepeat(t *testing.T) {
	h, repo, usage, c := creditHandler(t)
	cmd := createCommandVia(t, h, c, operatorSubject, tenantA, 30)
	w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/dispatch", tokenFor(t, c, secondSubject), "")
	if w.Code != 200 || decodeCommand(t, w).Status != cmdGranted {
		t.Fatalf("dispatch: %d %s", w.Code, w.Body)
	}
	if len(usage.requests) != 1 {
		t.Fatalf("one grant call: %d", len(usage.requests))
	}
	g := usage.requests[0]
	if g.Key != "admin:"+cmd.ID || g.Ref != cmd.ID || g.AmountMS != 1_800_000 || g.TenantID != tenantA || g.Reason != "tester onboarding" ||
		g.Actor != operatorSubject {
		t.Fatalf("the grant carries the frozen payload with the CREATING admin as actor: %+v", g)
	}
	if w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/dispatch", tokenFor(t, c, operatorSubject), ""); w.Code != 409 || len(usage.requests) != 1 {
		t.Fatalf("a second dispatch is a state conflict and sends nothing: %d calls=%d", w.Code, len(usage.requests))
	}
	ev := repo.eventsFor(cmd.ID)
	if len(ev) != 3 || ev[0] != (creditEvent{cmd.ID, operatorSubject, "created"}) || ev[1] != (creditEvent{cmd.ID, secondSubject, "dispatch_requested"}) ||
		ev[2] != (creditEvent{cmd.ID, secondSubject, "granted"}) {
		t.Fatalf("every step records which admin did it: %+v", ev)
	}
}

func TestACommitThenTimeoutIsReconciledByAnotherAdminWithTheSameKeyAndActor(t *testing.T) {
	h, repo, usage, c := creditHandler(t)
	cmd := createCommandVia(t, h, c, operatorSubject, tenantA, 5)
	usage.answers = []usageAnswer{{status: 0, err: context.DeadlineExceeded, commit: true}} // committed on the ledger, caller timed out
	w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/dispatch", tokenFor(t, c, operatorSubject), "")
	if w.Code != 202 || decodeCommand(t, w).Status != cmdPendingReconc {
		t.Fatalf("an ambiguous outcome is pending_reconciliation: %d %s", w.Code, w.Body)
	}
	if len(usage.ledger) != 1 {
		t.Fatal("the ledger already holds the grant")
	}
	// Reopening the form shows the same command, not a new key.
	if again := createCommandVia(t, h, c, secondSubject, tenantA, 5); again.ID != cmd.ID {
		t.Fatalf("an unresolved command is reused: %s vs %s", again.ID, cmd.ID)
	}
	w = send(h, "POST", creditPrefix+"/"+cmd.ID+"/reconcile", tokenFor(t, c, secondSubject), "")
	got := decodeCommand(t, w)
	if w.Code != 200 || got.Status != cmdReplayed {
		t.Fatalf("reconcile by ANOTHER admin resolves to replayed: %d %s", w.Code, w.Body)
	}
	if len(usage.requests) != 2 || usage.requests[1].Key != usage.requests[0].Key || usage.requests[1].Actor != operatorSubject ||
		usage.requests[1].AmountMS != usage.requests[0].AmountMS || len(usage.ledger) != 1 {
		t.Fatalf("the retry is byte-identical (same key, same ORIGINAL actor) and credits nothing twice: %+v ledger=%v", usage.requests, usage.ledger)
	}
	ev := repo.eventsFor(cmd.ID)
	last := ev[len(ev)-1]
	if last.event != "replayed" || last.operator != secondSubject {
		t.Fatalf("the reconciling admin is audited separately: %+v", ev)
	}
}

func TestAClearRefusalIsRejectedAndNotReconcilable(t *testing.T) {
	h, _, usage, c := creditHandler(t)
	cmd := createCommandVia(t, h, c, operatorSubject, tenantA, 5)
	usage.answers = []usageAnswer{{status: 400}}
	w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/dispatch", tokenFor(t, c, operatorSubject), "")
	if w.Code != 200 || decodeCommand(t, w).Status != cmdRejected {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/reconcile", tokenFor(t, c, operatorSubject), ""); w.Code != 409 {
		t.Fatalf("a rejected command cannot be reconciled: %d", w.Code)
	}
	// A rejected command no longer blocks the tenant: a new command can be created.
	if next := createCommandVia(t, h, c, operatorSubject, tenantA, 5); next.ID == cmd.ID {
		t.Fatal("a new command is created after a rejection")
	}
}

func TestFailClosedBeforeDispatch(t *testing.T) {
	// The access audit cannot be written: nothing is read or sent.
	h, repo, usage, c := creditHandler(t)
	repo.auditErr = errors.New("audit down")
	if w := send(h, "POST", creditPrefix, tokenFor(t, c, operatorSubject), createBody(tenantA, 5, "reason ok")); w.Code != 503 || len(repo.commands) != 0 {
		t.Fatalf("no audit, no command: %d", w.Code)
	}
	repo.auditErr = nil
	cmd := createCommandVia(t, h, c, operatorSubject, tenantA, 5)
	// The durable dispatch_requested record cannot be written: no call.
	repo.beginErr = errors.New("db down")
	if w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/dispatch", tokenFor(t, c, operatorSubject), ""); w.Code != 503 || len(usage.requests) != 0 {
		t.Fatalf("no durable pre-dispatch record, no grant call: %d calls=%d", w.Code, len(usage.requests))
	}
}

func TestAnOutcomeThatCannotBeSavedLeavesTheCommandForReconciliation(t *testing.T) {
	h, repo, usage, c := creditHandler(t)
	cmd := createCommandVia(t, h, c, operatorSubject, tenantA, 5)
	repo.finishErr = errors.New("db down after the grant")
	w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/dispatch", tokenFor(t, c, operatorSubject), "")
	if w.Code != 503 || !strings.Contains(w.Body.String(), "CREDIT_COMMAND_STATE_NOT_SAVED") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got, _ := repo.GetCreditCommand(context.Background(), cmd.ID); got.Status != cmdDispatching {
		t.Fatalf("the command stays dispatching: %s", got.Status)
	}
	repo.finishErr = nil
	if w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/reconcile", tokenFor(t, c, secondSubject), ""); w.Code != 409 {
		t.Fatalf("a dispatching command is not reconcilable until it is stale (its dispatch may be in flight): %d", w.Code)
	}
	repo.stale[cmd.ID] = true
	w = send(h, "POST", creditPrefix+"/"+cmd.ID+"/reconcile", tokenFor(t, c, secondSubject), "")
	if w.Code != 200 || decodeCommand(t, w).Status != cmdReplayed || len(usage.ledger) != 1 {
		t.Fatalf("reconcile settles it without a second credit: %d %s ledger=%v", w.Code, w.Body, usage.ledger)
	}
}

func TestCreditSummaryIsAnAdminOnlyAuditedRead(t *testing.T) {
	h, repo, usage, c := creditHandler(t)
	expiry := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	usage.summary = creditSummary{BalanceMS: 90_000, GrantedMS: 100_000, UsedMS: 10_000, NearestExpiresAt: &expiry, Lots: []creditSummaryLot{{ID: "lot", GrantedMS: 100000, RemainingMS: 90000, AvailableAt: expiry.Add(-time.Hour), ExpiresAt: &expiry}}}
	w := send(h, "GET", adminPrefix+"tenants/"+tenantA+"/credit-summary", tokenFor(t, c, operatorSubject), "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"balance_ms":90000`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), `"nearest_expires_at":"2026-10-27T00:00:00Z"`) || !strings.Contains(w.Body.String(), `"lots":[{"id":"lot"`) {
		t.Fatalf("expiry fields dropped: %s", w.Body)
	}
	if len(repo.audits) == 0 || repo.audits[len(repo.audits)-1].Route != creditSummaryRoute {
		t.Fatalf("the read is audited first: %+v", repo.audits)
	}
	if w := send(h, "GET", adminPrefix+"tenants/not-a-uuid/credit-summary", tokenFor(t, c, operatorSubject), ""); w.Code != 400 {
		t.Fatalf("%d", w.Code)
	}
	usage.sumErr = errors.New("down")
	if w := send(h, "GET", adminPrefix+"tenants/"+tenantA+"/credit-summary", tokenFor(t, c, operatorSubject), ""); w.Code != 503 {
		t.Fatalf("%d", w.Code)
	}
	if w := send(h, "GET", adminPrefix+"tenants/"+tenantA+"/credit-summary", merchantToken(t, c, "owner"), ""); w.Code != 403 {
		t.Fatalf("a merchant token is refused: %d", w.Code)
	}
}

func TestCreditWritesHaveATighterRateLimit(t *testing.T) {
	h, _, _, c := creditHandler(t)
	tok := tokenFor(t, c, operatorSubject)
	last := 0
	for i := 0; i < creditWritePerMinute+2; i++ {
		last = send(h, "POST", creditPrefix, tok, createBody(tenantA, 5, "reason ok")).Code
	}
	if last != 429 {
		t.Fatalf("writes beyond %d per minute are limited: last status %d", creditWritePerMinute, last)
	}
}

func TestClassifyGrant(t *testing.T) {
	for _, tc := range []struct {
		status    int
		replayed  bool
		err       error
		reconcile bool
		want      string
	}{
		{200, false, nil, false, cmdGranted}, {200, true, nil, false, cmdReplayed}, {200, true, nil, true, cmdReplayed},
		// first dispatch: a clear 4xx proves nothing committed
		{400, false, nil, false, cmdRejected}, {401, false, nil, false, cmdRejected}, {404, false, nil, false, cmdRejected},
		// 409 = the key already exists with other content: a credit exists
		{409, false, nil, false, cmdPendingReconc}, {409, false, nil, true, cmdPendingReconc},
		// reconcile: a refusal proves nothing about a grant that may already have committed
		{400, false, nil, true, cmdPendingReconc}, {401, false, nil, true, cmdPendingReconc}, {404, false, nil, true, cmdPendingReconc},
		{408, false, nil, false, cmdPendingReconc}, {429, false, nil, false, cmdPendingReconc},
		{500, false, nil, false, cmdPendingReconc}, {503, false, nil, true, cmdPendingReconc},
		{0, false, context.DeadlineExceeded, false, cmdPendingReconc}, {200, false, errors.New("x"), false, cmdPendingReconc},
	} {
		if got, _ := classifyGrant(tc.status, tc.replayed, tc.err, tc.reconcile); got != tc.want {
			t.Fatalf("%+v -> %s, want %s", tc, got, tc.want)
		}
	}
}

// The double-credit scenario: the first dispatch committed but its reply was lost; the reconcile then
// gets a refusal (for example the usage secret was rotated). The command must NOT become `rejected`
// (which would unblock the tenant and invite a second grant under a new key).
func TestAReconcileRefusalNeverMarksACommittedGrantRejected(t *testing.T) {
	h, repo, usage, c := creditHandler(t)
	cmd := createCommandVia(t, h, c, operatorSubject, tenantA, 5)
	usage.answers = []usageAnswer{{status: 0, err: context.DeadlineExceeded, commit: true}, {status: 401}}
	if w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/dispatch", tokenFor(t, c, operatorSubject), ""); w.Code != 202 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/reconcile", tokenFor(t, c, secondSubject), "")
	got := decodeCommand(t, w)
	if w.Code != 202 || got.Status != cmdPendingReconc {
		t.Fatalf("a refused reconcile keeps the command pending: %d %s", w.Code, w.Body)
	}
	if again := createCommandVia(t, h, c, operatorSubject, tenantA, 5); again.ID != cmd.ID {
		t.Fatalf("the tenant is still blocked by the unresolved command, so no second key can be created: %s vs %s", again.ID, cmd.ID)
	}
	if len(usage.ledger) != 1 {
		t.Fatalf("one credit exists: %v", usage.ledger)
	}
	last := repo.eventsFor(cmd.ID)
	if last[len(last)-1].event != "failed" {
		t.Fatalf("the refusal is recorded as a failed reconcile: %+v", last)
	}
	usage.answers = nil // the secret is fixed: the next reconcile resolves it
	w = send(h, "POST", creditPrefix+"/"+cmd.ID+"/reconcile", tokenFor(t, c, secondSubject), "")
	if decodeCommand(t, w).Status != cmdReplayed || len(usage.ledger) != 1 {
		t.Fatalf("%d %s ledger=%v", w.Code, w.Body, usage.ledger)
	}
}

func TestCreditConfigValidation(t *testing.T) {
	good := testConfig()
	good.ReadDSN, good.AuditDSN = "postgres://r@h/d", "postgres://a@h/d"
	good.CreditEnabled = true
	good.CommandsDSN = "postgres://c@h/d"
	good.UsageURL, good.UsageSecret, good.MaxGrantMinutes = "http://usage-service:8008", strings.Repeat("s", 16), 600
	if err := good.validate(); err != nil {
		t.Fatalf("a complete configuration is valid: %v", err)
	}
	for name, mutate := range map[string]func(*adminConfig){
		"no commands DSN":   func(c *adminConfig) { c.CommandsDSN = "" },
		"commands = reader": func(c *adminConfig) { c.CommandsDSN = c.ReadDSN },
		"commands = audit":  func(c *adminConfig) { c.CommandsDSN = c.AuditDSN },
		"no usage url":      func(c *adminConfig) { c.UsageURL = "" },
		"url with userinfo": func(c *adminConfig) { c.UsageURL = "http://u:p@usage:8008" },
		"short secret":      func(c *adminConfig) { c.UsageSecret = "short" },
		"cap too large":     func(c *adminConfig) { c.MaxGrantMinutes = 100000 },
	} {
		c := good
		mutate(&c)
		if err := c.validate(); err == nil {
			t.Fatalf("%s must be refused", name)
		}
	}
	off := good
	off.CreditEnabled, off.CommandsDSN, off.UsageURL, off.UsageSecret = false, "", "", ""
	if err := off.validate(); err != nil {
		t.Fatalf("disabled credit grants need none of it: %v", err)
	}
}

func TestReasonAndIdentifiersAreValidatedStrictly(t *testing.T) {
	h, repo, _, c := creditHandler(t)
	tok := tokenFor(t, c, operatorSubject)
	long := strings.Repeat("x", maxReasonRunes+1)
	for name, body := range map[string]string{
		"reason longer than the ledger column": createBody(tenantA, 5, long),
		"control character in the reason":      `{"tenant_id":"` + tenantA + `","minutes":5,"reason":"bad\u0000reason"}`,
		"zero-width characters only":           `{"tenant_id":"` + tenantA + `","minutes":5,"reason":"\u200b\u200b\u200b"}`,
		"bidi override in the reason":          `{"tenant_id":"` + tenantA + `","minutes":5,"reason":"ok\u202ereason"}`,
		"urn form of the tenant id":            createBody("urn:uuid:"+tenantA, 5, "reason ok"),
		"braced tenant id":                     createBody("{"+tenantA+"}", 5, "reason ok"),
		"compact (32 hex) tenant id":           createBody(strings.ReplaceAll(tenantA, "-", ""), 5, "reason ok"),
	} {
		if w := send(h, "POST", creditPrefix, tok, body); w.Code != 400 {
			t.Fatalf("%s must be 400, got %d", name, w.Code)
		}
	}
	if len(repo.commands) != 0 {
		t.Fatal("nothing created")
	}
	if w := send(h, "POST", creditPrefix, tok, createBody(tenantA, 5, strings.Repeat("x", maxReasonRunes))); w.Code != 201 {
		t.Fatalf("a reason of exactly the ledger limit is accepted: %d", w.Code)
	}
	if w := send(h, "POST", creditPrefix+"/urn:uuid:"+uuid.NewString()+"/dispatch", tok, ""); w.Code != 400 {
		t.Fatalf("a non-canonical command id is 400: %d", w.Code)
	}
	if w := send(h, "GET", adminPrefix+"tenants/{"+tenantA+"}/credit-summary", tok, ""); w.Code != 400 {
		t.Fatalf("a non-canonical tenant id is 400: %d", w.Code)
	}
}

// A dispatch whose outcome is a definite 4xx must not overwrite a state that someone else already
// resolved, and must not mark a reconciled command rejected.
func TestALateOutcomeNeverOverwritesAResolvedCommand(t *testing.T) {
	h, repo, usage, c := creditHandler(t)
	cmd := createCommandVia(t, h, c, operatorSubject, tenantA, 5)
	// During the dispatch call another admin's reconcile resolves the command.
	usage.onGrant = func() {
		repo.cmu.Lock()
		repo.commands[cmd.ID].Status = cmdGranted
		repo.cmu.Unlock()
	}
	usage.answers = []usageAnswer{{status: 400}}
	w := send(h, "POST", creditPrefix+"/"+cmd.ID+"/dispatch", tokenFor(t, c, operatorSubject), "")
	if w.Code != 409 {
		t.Fatalf("the late outcome is a state conflict: %d %s", w.Code, w.Body)
	}
	if got, _ := repo.GetCreditCommand(context.Background(), cmd.ID); got.Status != cmdGranted {
		t.Fatalf("a resolved command is never overwritten: %s", got.Status)
	}
}
