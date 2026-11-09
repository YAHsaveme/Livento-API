package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// ---- wallet commands (fake store) -------------------------------------------------------------

type memWalletRepo struct {
	*memCreditRepo
	specs []walletCommandSpec
}

func (m *memWalletRepo) CreateWalletCommand(_ context.Context, sp walletCommandSpec) (creditCommand, bool, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	m.specs = append(m.specs, sp)
	if c, ok := m.commands[sp.ID]; ok && sp.ID != "" {
		if !sameWalletPayload(*c, sp) {
			return creditCommand{}, false, errIdempotencyReused
		}
		return *c, false, nil
	}
	if sp.Trial && !sp.DupConfirmed {
		var prior []creditCommand
		for _, c := range m.commands {
			if c.TenantID == sp.TenantID && c.Trial && c.Status != cmdRejected {
				prior = append(prior, *c)
			}
		}
		if len(prior) > 0 {
			return creditCommand{}, false, &trialDuplicateError{prior}
		}
	}
	for _, c := range m.commands {
		if c.TenantID == sp.TenantID && (c.Status == cmdDraft || c.Status == cmdDispatching || c.Status == cmdPendingReconc) {
			return *c, false, nil
		}
	}
	id := sp.ID
	if id == "" {
		id = uuid.NewString()
	}
	c := &creditCommand{ID: id, TenantID: sp.TenantID, AmountMS: sp.AmountMS, Minutes: sp.AmountMS / 60000, Reason: sp.Reason, Status: cmdDraft,
		CreatedBy: sp.Operator, CreatedAt: time.Now(), UpdatedAt: time.Now(), GrantKey: "admin:" + id, Wallet: sp.Wallet, Action: sp.Action,
		Trial: sp.Trial, DuplicateTrialConfirmed: sp.DupConfirmed, ExpiresAt: sp.ExpiresAt, ValiditySeconds: sp.ValiditySeconds}
	if sp.Wallet == walletPhoto {
		c.AmountUnits = &sp.AmountUnits
	}
	if sp.ConsumeKey != "" {
		c.ConsumeKey = &sp.ConsumeKey
	}
	if sp.Ref != "" {
		c.Ref = &sp.Ref
	}
	m.commands[id] = c
	return *c, true, nil
}

// walletUsage adds the new operations to fakeUsage.
type walletUsage struct {
	fakeUsage
	applied []creditCommand
	answer  usageAnswerCode
	view    map[string]walletSide
	viewErr error
}

type usageAnswerCode struct {
	status int
	code   string
}

func (u *walletUsage) Apply(_ context.Context, c creditCommand) (int, bool, string, error) {
	u.applied = append(u.applied, c)
	if u.answer.status == 0 {
		return 200, false, "", nil
	}
	return u.answer.status, false, u.answer.code, nil
}

func (u *walletUsage) AdminWalletView(_ context.Context, wallet, _ string, _ int, _ time.Time) (walletSide, error) {
	return u.view[wallet], u.viewErr
}

func walletHandler(t *testing.T) (*handler, *memWalletRepo, *walletUsage, adminConfig) {
	t.Helper()
	c := testConfig()
	c.CreditEnabled, c.MaxGrantMinutes = true, 600
	repo := &memWalletRepo{memCreditRepo: newMemCreditRepo()}
	usage := &walletUsage{}
	h := newHandler(c, repo, time.Now)
	h.granter = usage
	return h, repo, usage, c
}

func post(t *testing.T, h *handler, c adminConfig, body string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", creditPrefix, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+tokenFor(t, c, operatorSubject))
	if len(header) == 2 {
		r.Header.Set(header[0], header[1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestWalletCommandInputIsValidatedStrictly(t *testing.T) {
	h, repo, _, c := walletHandler(t)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	for name, body := range map[string]string{
		"credit over the cap":        `{"tenant_id":"` + tenantA + `","wallet":"photo","units":5001,"reason":"reason ok"}`,
		"credit zero":                `{"tenant_id":"` + tenantA + `","wallet":"photo","units":0,"reason":"reason ok"}`,
		"credit with minutes":        `{"tenant_id":"` + tenantA + `","wallet":"photo","units":5,"minutes":5,"reason":"reason ok"}`,
		"minutes with credit":        `{"tenant_id":"` + tenantA + `","minutes":5,"units":5,"reason":"reason ok"}`,
		"refund of minutes":          `{"tenant_id":"` + tenantA + `","action":"refund","minutes":5,"reason":"reason ok"}`,
		"unknown wallet":             `{"tenant_id":"` + tenantA + `","wallet":"gold","minutes":5,"reason":"reason ok"}`,
		"the credit wallet is gone":  `{"tenant_id":"` + tenantA + `","wallet":"credit","units":5,"reason":"reason ok"}`,
		"the credit field is gone":   `{"tenant_id":"` + tenantA + `","wallet":"photo","credit":5,"reason":"reason ok"}`,
		"video over the cap":         `{"tenant_id":"` + tenantA + `","wallet":"video","units":5001,"reason":"reason ok"}`,
		"unknown action":             `{"tenant_id":"` + tenantA + `","action":"burn","minutes":5,"reason":"reason ok"}`,
		"deduct with expiry":         `{"tenant_id":"` + tenantA + `","action":"deduct","minutes":5,"expires_at":"` + future + `","reason":"reason ok"}`,
		"consume key on a grant":     `{"tenant_id":"` + tenantA + `","wallet":"photo","units":5,"consume_key":"k","reason":"reason ok"}`,
		"refund with key and expiry": `{"tenant_id":"` + tenantA + `","wallet":"photo","action":"refund","units":5,"consume_key":"k","expires_at":"` + future + `","reason":"reason ok"}`,
		"expiry in the past":         `{"tenant_id":"` + tenantA + `","minutes":5,"expires_at":"` + past + `","reason":"reason ok"}`,
		"trial without reason":       `{"tenant_id":"` + tenantA + `","trial":true}`,
		"trial deduct":               `{"tenant_id":"` + tenantA + `","trial":true,"action":"deduct","reason":"reason ok"}`,
		"trial on credit":            `{"tenant_id":"` + tenantA + `","trial":true,"wallet":"photo","units":5,"reason":"reason ok"}`,
		"confirm without trial":      `{"tenant_id":"` + tenantA + `","minutes":5,"confirm_duplicate_trial":true,"reason":"reason ok"}`,
	} {
		if w := post(t, h, c, body); w.Code != 400 {
			t.Fatalf("%s must be 400, got %d %s", name, w.Code, w.Body)
		}
	}
	if w := post(t, h, c, `{"tenant_id":"`+tenantA+`","minutes":5,"reason":"reason ok"}`, "Idempotency-Key", "nope"); w.Code != 400 {
		t.Fatalf("a malformed Idempotency-Key is 400: %d", w.Code)
	}
	if len(repo.specs) != 0 {
		t.Fatal("invalid input reaches no store")
	}
}

func TestTrialIsExactlyTenMinutesForSevenDaysAndWarnsOnADuplicate(t *testing.T) {
	h, repo, _, c := walletHandler(t)
	w := post(t, h, c, `{"tenant_id":"`+tenantA+`","trial":true,"minutes":999,"reason":"first trial"}`)
	cmd := decodeCommand(t, w)
	if w.Code != 201 || cmd.AmountMS != 600_000 || cmd.ValiditySeconds == nil || *cmd.ValiditySeconds != 7*86400 || !cmd.Trial {
		t.Fatalf("trial shape: %d %+v", w.Code, cmd)
	}
	repo.commands[cmd.ID].Status = cmdGranted
	w = post(t, h, c, `{"tenant_id":"`+tenantA+`","trial":true,"reason":"second trial"}`)
	var warn struct {
		Error   struct{ Code string } `json:"error"`
		Details struct {
			Previous  []map[string]any `json:"previous"`
			ConfirmBy string           `json:"confirm_with"`
		} `json:"details"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &warn); err != nil || w.Code != 409 || warn.Error.Code != "TRIAL_ALREADY_GRANTED" ||
		len(warn.Details.Previous) != 1 || warn.Details.Previous[0]["command_id"] != cmd.ID || warn.Details.ConfirmBy != "confirm_duplicate_trial" {
		t.Fatalf("duplicate warning: %d %s", w.Code, w.Body)
	}
	if len(repo.commands) != 1 {
		t.Fatal("the warning creates nothing")
	}
	// The earlier command is resolved: confirming creates a new one and records the override on the command.
	repo.commands[cmd.ID].Status = cmdRejected
	repo.commands[cmd.ID].Status = cmdGranted
	w = post(t, h, c, `{"tenant_id":"`+tenantA+`","trial":true,"confirm_duplicate_trial":true,"reason":"agreed duplicate"}`)
	second := decodeCommand(t, w)
	if w.Code != 201 || !second.DuplicateTrialConfirmed || second.ID == cmd.ID {
		t.Fatalf("override: %d %+v", w.Code, second)
	}
	// A trial of another tenant is unaffected; a rejected earlier trial never warns.
	other := "33333333-3333-4333-8333-333333333333"
	if w := post(t, h, c, `{"tenant_id":"`+other+`","trial":true,"reason":"other tenant"}`); w.Code != 201 {
		t.Fatalf("another tenant: %d %s", w.Code, w.Body)
	}
}

func TestIdempotencyKeyIsTheCommandIdAndAReuseWithAnotherPayloadIsRefused(t *testing.T) {
	h, _, _, c := walletHandler(t)
	key := uuid.NewString()
	body := `{"tenant_id":"` + tenantA + `","wallet":"photo","units":50,"reason":"goodwill credit"}`
	first := post(t, h, c, body, "Idempotency-Key", key)
	cmd := decodeCommand(t, first)
	if first.Code != 201 || cmd.ID != key || cmd.GrantKey != "admin:"+key || cmd.Wallet != walletPhoto || cmd.AmountUnits == nil || *cmd.AmountUnits != 50 {
		t.Fatalf("%d %+v", first.Code, cmd)
	}
	if again := post(t, h, c, body, "Idempotency-Key", key); again.Code != 200 || decodeCommand(t, again).ID != key {
		t.Fatalf("same key and payload replays: %d %s", again.Code, again.Body)
	}
	other := strings.Replace(body, `"units":50`, `"units":51`, 1)
	if w := post(t, h, c, other, "Idempotency-Key", key); w.Code != 409 || !strings.Contains(w.Body.String(), "IDEMPOTENCY_KEY_REUSED") {
		t.Fatalf("same key, other payload: %d %s", w.Code, w.Body)
	}
}

func dispatchOf(t *testing.T, h *handler, c adminConfig, id string) *httptest.ResponseRecorder {
	t.Helper()
	return send(h, "POST", creditPrefix+"/"+id+"/dispatch", tokenFor(t, c, operatorSubject), "")
}

func TestCreditOperationsDispatchThroughTheWalletApplierAndRefusalsAreRejected(t *testing.T) {
	h, repo, usage, c := walletHandler(t)
	cmd := decodeCommand(t, post(t, h, c, `{"tenant_id":"`+tenantA+`","wallet":"photo","action":"deduct","units":20,"reason":"remove duplicate"}`))
	if w := dispatchOf(t, h, c, cmd.ID); w.Code != 200 || len(usage.applied) != 1 || usage.applied[0].Action != actionDeduct || len(usage.requests) != 0 {
		t.Fatalf("credit deduct goes to Apply, never to the minute grant: %d %s", w.Code, w.Body)
	}
	if repo.commands[cmd.ID].Status != cmdGranted {
		t.Fatalf("status %s", repo.commands[cmd.ID].Status)
	}
	// Not enough credit: a definite refusal frees the tenant.
	usage.answer = usageAnswerCode{409, "UNIT_WALLET_INSUFFICIENT"}
	refused := decodeCommand(t, post(t, h, c, `{"tenant_id":"`+tenantA+`","wallet":"photo","action":"deduct","units":999,"reason":"too much"}`))
	if w := dispatchOf(t, h, c, refused.ID); w.Code != 200 || repo.commands[refused.ID].Status != cmdRejected {
		t.Fatalf("insufficient is rejected: %d %s %s", w.Code, w.Body, repo.commands[refused.ID].Status)
	}
	// A key conflict proves an entry exists: it stays ambiguous.
	usage.answer = usageAnswerCode{409, "UNIT_WALLET_KEY_CONFLICT"}
	conflict := decodeCommand(t, post(t, h, c, `{"tenant_id":"`+tenantA+`","wallet":"photo","action":"refund","units":5,"consume_key":"gen:1","reason":"refund generation"}`))
	if w := dispatchOf(t, h, c, conflict.ID); w.Code != 202 || repo.commands[conflict.ID].Status != cmdPendingReconc {
		t.Fatalf("key conflict is ambiguous: %d %s", w.Code, w.Body)
	}
	if got := usage.applied[len(usage.applied)-1]; got.ConsumeKey == nil || *got.ConsumeKey != "gen:1" {
		t.Fatalf("the consume key travels with the command: %+v", got)
	}
}

func TestClassifyOutcomeTreatsOnlyPreWriteRefusalsAsDefinite(t *testing.T) {
	for code, want := range map[string]string{"UNIT_CONSUMPTION_FENCED": cmdRejected, "UNIT_WALLET_INSUFFICIENT": cmdRejected, "UNIT_WALLET_NOT_REFUNDABLE": cmdRejected, "LIVE_CREDIT_INSUFFICIENT": cmdRejected,
		"UNIT_WALLET_KEY_CONFLICT": cmdPendingReconc, "LIVE_CREDIT_KEY_CONFLICT": cmdPendingReconc, "": cmdPendingReconc} {
		if got, _ := classifyOutcome(409, code, false, nil, false); got != want {
			t.Errorf("409 %q -> %s, want %s", code, got, want)
		}
	}
	if got, ev := classifyOutcome(409, "UNIT_WALLET_INSUFFICIENT", false, nil, true); got != cmdPendingReconc || ev != "failed" {
		t.Errorf("a refusal during a reconcile proves nothing: %s %s", got, ev)
	}
	if got, _ := classifyOutcome(200, "", false, nil, false); got != cmdGranted {
		t.Errorf("200 is granted: %s", got)
	}
}

// ---- wallet view -----------------------------------------------------------------------------

func TestTenantWalletsIsAnAuditedAdminReadOfBothWallets(t *testing.T) {
	h, repo, usage, c := walletHandler(t)
	usage.view = map[string]walletSide{walletMinutes: {Unit: "ms", Balance: 60_000, Lots: []walletLotView{}, Ledger: []walletEntryView{}}, walletPhoto: {Unit: "units", Balance: 7, Lots: []walletLotView{}, Ledger: []walletEntryView{}}, walletVideo: {Unit: "units", Balance: 2, Lots: []walletLotView{}, Ledger: []walletEntryView{}}}
	path := adminPrefix + "tenants/" + tenantA + "/wallets"
	w := send(h, "GET", path+"?limit=5", tokenFor(t, c, operatorSubject), "")
	var out tenantWalletsView
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || out.Minutes.Balance != 60_000 || out.Photo.Balance != 7 || out.Video.Balance != 2 || out.TenantID != tenantA {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if last := repo.audits[len(repo.audits)-1]; last.Route != tenantWalletsRoute || last.Outcome != "allowed" {
		t.Fatalf("audited: %+v", repo.audits)
	}
	for name, p := range map[string]string{"limit 0": path + "?limit=0", "limit 101": path + "?limit=101", "extra": path + "?x=1", "bad tenant": adminPrefix + "tenants/nope/wallets"} {
		if w := send(h, "GET", p, tokenFor(t, c, operatorSubject), ""); w.Code != 400 {
			t.Fatalf("%s: %d", name, w.Code)
		}
	}
	if w := send(h, "POST", path, tokenFor(t, c, operatorSubject), ""); w.Code != 404 {
		t.Fatalf("write method: %d", w.Code)
	}
	usage.viewErr = errors.New("down")
	if w := send(h, "GET", path, tokenFor(t, c, operatorSubject), ""); w.Code != 503 {
		t.Fatalf("usage down: %d", w.Code)
	}
	repo.auditErr = errors.New("audit down")
	usage.viewErr = nil
	if w := send(h, "GET", path, tokenFor(t, c, operatorSubject), ""); w.Code != 503 {
		t.Fatalf("fail closed on audit: %d", w.Code)
	}
}

func TestSourceOfKeyAndLotStatus(t *testing.T) {
	now := time.Now()
	for key, want := range map[string]walletSource{"grant:admin:abc": {"admin", "abc"}, "admin:abc": {"admin", "abc"}, "grant:order:o1": {"order", "o1"}, "order:o1": {"order", "o1"}, "legacy": {"legacy", ""}, "x": {"other", "x"}} {
		if got := sourceOfKey(key); got != want {
			t.Errorf("%s -> %+v", key, got)
		}
	}
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	for want, got := range map[string]string{"expired": lotStatus(5, past, &past, now), "exhausted": lotStatus(0, past, nil, now), "scheduled": lotStatus(5, future, nil, now), "active": lotStatus(5, past, &future, now)} {
		if want != got {
			t.Errorf("status %s != %s", want, got)
		}
	}
}

// ---- usage client ----------------------------------------------------------------------------

func TestUsageClientApplySendsTheRightRequestAndReadsTheRefusalCode(t *testing.T) {
	var path string
	var body map[string]any
	answer, status := `{"success":true,"data":{"balance":3,"replayed":false}}`, 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		body = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Header.Get("X-Livento-Internal-Secret") != "secret-secret-1234" {
			t.Error("the internal secret is sent")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	client := newUsageClient(srv.URL, "secret-secret-1234")
	credit := int64(9)
	consume := "gen:1"
	for name, tc := range map[string]struct {
		cmd  creditCommand
		path string
		key  string
	}{
		"minutes deduct": {creditCommand{Action: actionDeduct, AmountMS: 60000}, "/internal/v1/live-credits/deductions", "deduct_key"},
		"video deduct":   {creditCommand{Wallet: walletVideo, Action: actionDeduct, AmountUnits: &credit}, "/internal/v1/unit-wallet/consumptions", "request_key"},
		"video grant":    {creditCommand{Wallet: walletVideo, Action: actionGrant, AmountUnits: &credit}, "/internal/v1/unit-wallet/grants", "grant_key"},
		"credit deduct":  {creditCommand{Wallet: walletPhoto, Action: actionDeduct, AmountUnits: &credit}, "/internal/v1/unit-wallet/consumptions", "request_key"},
		"credit refund":  {creditCommand{Wallet: walletPhoto, Action: actionRefund, AmountUnits: &credit, ConsumeKey: &consume}, "/internal/v1/unit-wallet/refunds", "refund_key"},
		"credit restore": {creditCommand{Wallet: walletPhoto, Action: actionRefund, AmountUnits: &credit}, "/internal/v1/unit-wallet/grants", "grant_key"},
		"credit grant":   {creditCommand{Wallet: walletPhoto, Action: actionGrant, AmountUnits: &credit}, "/internal/v1/unit-wallet/grants", "grant_key"},
	} {
		tc.cmd.GrantKey, tc.cmd.TenantID, tc.cmd.CreatedBy, tc.cmd.Reason = "admin:k1", tenantA, "op", "because"
		st, replayed, code, err := client.Apply(context.Background(), tc.cmd)
		wantKind := tc.cmd.Wallet
		if err != nil || st != 200 || replayed || code != "" || path != tc.path || body[tc.key] != "admin:k1" || (wantKind != "" && wantKind != walletMinutes && body["unit_kind"] != wantKind) {
			t.Fatalf("%s: %d %v %q %v path=%s body=%v", name, st, replayed, code, err, path, body)
		}
	}
	status, answer = 409, `{"success":false,"error":{"code":"UNIT_WALLET_INSUFFICIENT","message":"x"}}`
	if st, _, code, err := client.Apply(context.Background(), creditCommand{Wallet: walletPhoto, Action: actionDeduct, AmountUnits: &credit, GrantKey: "admin:k2"}); err != nil || st != 409 || code != "UNIT_WALLET_INSUFFICIENT" {
		t.Fatalf("refusal: %d %q %v", st, code, err)
	}
	status, answer = 200, `{"unrelated":true}`
	if _, _, _, err := client.Apply(context.Background(), creditCommand{Wallet: walletPhoto, Action: actionDeduct, AmountUnits: &credit, GrantKey: "admin:k3"}); err == nil {
		t.Fatal("a 200 that is not a wallet answer proves nothing")
	}
}

func TestUsageClientAdminWalletViewMergesBothWireShapes(t *testing.T) {
	now := time.Now().UTC()
	exp := now.Add(48 * time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "live-credits") {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
				"lots":   []map[string]any{{"id": "l1", "source_key": "grant:order:o9", "granted_ms": 120000, "remaining_ms": 60000, "available_at": now.Add(-time.Hour), "expires_at": exp}},
				"ledger": []map[string]any{{"kind": "adjustment", "direction": "debit", "amount_ms": 60000, "reason_code": "fix", "actor_id": "op", "key": "deduct:admin:1", "created_at": now}}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"lots":   []map[string]any{{"id": "c1", "source_key": "admin:cmd1", "granted": 50, "remaining": 0, "available_at": now.Add(-time.Hour), "expires_at": nil}},
			"ledger": []map[string]any{{"kind": "consume", "amount": 50, "reason": "use", "actor_id": "svc", "key": "k", "created_at": now}}})
	}))
	defer srv.Close()
	client := newUsageClient(srv.URL, "secret-secret-1234")
	m, err := client.AdminWalletView(context.Background(), walletMinutes, tenantA, 20, now)
	if err != nil || m.Unit != "ms" || m.Balance != 60000 || m.NearestExpiresAt == nil || m.Lots[0].Source != (walletSource{"order", "o9"}) || m.Ledger[0].Direction != "out" || m.Ledger[0].Reason != "fix" {
		t.Fatalf("minutes: %+v %v", m, err)
	}
	cr, err := client.AdminWalletView(context.Background(), walletPhoto, tenantA, 20, now)
	if err != nil || cr.Unit != "units" || cr.Balance != 0 || cr.Lots[0].Status != "exhausted" || cr.Lots[0].Source.Type != "admin" || cr.Ledger[0].Direction != "out" {
		t.Fatalf("photo units: %+v %v", cr, err)
	}
}

// ---- plans (fake store) ----------------------------------------------------------------------

type memPlans struct {
	stubRepository
	mu       sync.Mutex
	plans    map[string]planView
	history  []string
	required []string        // entitlement keys every sellable plan carries (the `month` plan's)
	inUse    map[string]bool // plans referenced by an order or subscription
}

func (m *memPlans) ListPlans(context.Context) ([]planView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []planView{}
	for _, p := range m.plans {
		out = append(out, p)
	}
	return out, nil
}

func (m *memPlans) CreatePlan(_ context.Context, p planView, copyFrom, operator string) (planView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.plans[p.Code]; ok {
		return p, errPlanExists
	}
	if copyFrom != "" {
		if _, ok := m.plans[copyFrom]; !ok {
			return p, errCopySource
		}
	}
	p.CreatedAt, p.UpdatedAt = time.Now().UTC().Truncate(time.Microsecond), time.Now().UTC().Truncate(time.Microsecond)
	m.plans[p.Code] = p
	m.history = append(m.history, "create:"+p.Code+":"+operator)
	return p, nil
}

func (m *memPlans) UpdatePlan(_ context.Context, code string, expected time.Time, operator string, mutate func(planView) (planView, error)) (planView, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.plans[code]
	if !ok {
		return cur, errPlanNotFound
	}
	if !cur.UpdatedAt.Equal(expected) {
		return cur, planConflict{cur}
	}
	next, err := mutate(cur)
	if err != nil {
		return cur, err
	}
	if (next.IsActive && !cur.IsActive) || (next.CheckoutEnabled && !cur.CheckoutEnabled) {
		if missingEntitlements(cur.entitlementKeys, m.required) {
			return cur, planEntitlementsRequired{}
		}
	}
	if field := lockedField(cur, next); field != "" && m.inUse[code] {
		return cur, planLocked{field}
	}
	next.UpdatedAt = cur.UpdatedAt.Add(time.Second)
	m.plans[code] = next
	m.history = append(m.history, "update:"+code+":"+operator)
	return next, nil
}

func plansHandler(t *testing.T) (*handler, *memPlans, adminConfig) {
	t.Helper()
	c := testConfig()
	c.PlansEnabled = true
	t0 := time.Now().UTC().Truncate(time.Microsecond)
	secs := int64(30 * 86400)
	repo := &memPlans{plans: map[string]planView{
		"live30": {Code: "live30", Name: "Live Basic", AmountVND: 249000, OriginalAmountVND: 249000, ProductKind: "plan", BillingPeriodUnit: "day", BillingPeriodCount: 30,
			ValidityDays: 30, LiveMinutes: 30, PhotoUnits: 50, ValiditySeconds: &secs, BenefitGroups: []benefitGroup{}, IsActive: true, CheckoutEnabled: true, SortOrder: 70, CreatedAt: t0, UpdatedAt: t0},
		"free": {Code: "free", Name: "Free", ProductKind: "plan", BillingPeriodUnit: "month", BillingPeriodCount: 1, BenefitGroups: []benefitGroup{}, IsActive: true, CreatedAt: t0, UpdatedAt: t0},
	}}
	return newHandler(c, repo, time.Now), repo, c
}

func planCall(t *testing.T, h *handler, c adminConfig, method, path, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	w := send(h, method, adminPrefix+path, tokenFor(t, c, operatorSubject), body)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestPlanRoutesAreOffByDefaultAndAudited(t *testing.T) {
	c := testConfig()
	repo := &memPlans{plans: map[string]planView{}}
	h := newHandler(c, repo, time.Now)
	if w, out := planCall(t, h, c, "GET", "plans", ""); w.Code != 404 || errCode(out) != "PLANS_UNAVAILABLE" {
		t.Fatalf("off: %d %v", w.Code, out)
	}
	h, repo, c = plansHandler(t)
	if w, _ := planCall(t, h, c, "GET", "plans", ""); w.Code != 200 || repo.audits[len(repo.audits)-1].Route != plansRoute || repo.audits[len(repo.audits)-1].Outcome != "allowed" {
		t.Fatalf("list: %d %+v", w.Code, repo.audits)
	}
	if w, _ := planCall(t, h, c, "PATCH", "plans/live30", `{"name":"x"}`); w.Code != 400 || repo.audits[len(repo.audits)-1].Route != planCommandsRoute {
		t.Fatalf("a patch without the version is 400: %d", w.Code)
	}
	repo.auditErr = errors.New("down")
	if w, _ := planCall(t, h, c, "GET", "plans", ""); w.Code != 503 {
		t.Fatalf("fail closed: %d", w.Code)
	}
	repo.auditErr = nil
	tok := merchantToken(t, c, "owner")
	if w := send(h, "GET", adminPrefix+"plans", tok, ""); w.Code != 403 {
		t.Fatalf("merchant: %d", w.Code)
	}
}

func TestPatchPlanIsOptimisticValidatedAndNeverChangesTheCode(t *testing.T) {
	h, repo, c := plansHandler(t)
	v := repo.plans["live30"].UpdatedAt.Format(time.RFC3339Nano)
	w, out := planCall(t, h, c, "PATCH", "plans/live30", `{"expected_updated_at":"`+v+`","amount_vnd":259000,"photo_units":60,"is_featured":true}`)
	if w.Code != 200 || out["amount_vnd"].(float64) != 259000 || out["original_amount_vnd"].(float64) != 259000 || out["photo_units"].(float64) != 60 {
		t.Fatalf("patch: %d %v", w.Code, out)
	}
	// the old version is stale now
	w, out = planCall(t, h, c, "PATCH", "plans/live30", `{"expected_updated_at":"`+v+`","name":"Other"}`)
	cur, _ := out["current"].(map[string]any)
	if w.Code != 409 || errCode(out) != "PLAN_VERSION_CONFLICT" || cur["name"] != "Live Basic" {
		t.Fatalf("conflict: %d %v", w.Code, out)
	}
	v = repo.plans["live30"].UpdatedAt.Format(time.RFC3339Nano)
	pre := func(body string) string { return `{"expected_updated_at":"` + v + `",` + body + `}` }
	for name, body := range map[string]string{
		"code is immutable":    pre(`"code":"live31"`),
		"negative minutes":     pre(`"live_minutes":-1`),
		"minutes too high":     pre(`"live_minutes":525601`),
		"negative credit":      pre(`"photo_units":-5`),
		"original below price": pre(`"original_amount_vnd":1000`),
		"checkout under 1000":  pre(`"amount_vnd":500`),
		"empty name":           pre(`"name":"  "`),
		"validity 0":           pre(`"validity_days":0`),
		"validity 366":         pre(`"validity_days":366`),
		"benefit title":        pre(`"benefit_groups":[{"title":"","items":["a"]}]`),
		"unknown field":        pre(`"entitlements":{}`),
		"no benefit on sale":   pre(`"live_minutes":0,"photo_units":0`),
		"too many groups":      pre(`"benefit_groups":[` + strings.Repeat(`{"title":"t","items":[]},`, 10) + `{"title":"t","items":[]}]`),
		"sort order too high":  pre(`"sort_order":100001`),
		"rank negative":        pre(`"eligibility_rank":-1`),
		"description too long": pre(`"description":"` + strings.Repeat("x", 501) + `"`),
	} {
		h.writeStart = time.Time{} // the write budget is not what this loop proves
		if w, _ := planCall(t, h, c, "PATCH", "plans/live30", body); w.Code != 400 && w.Code != 422 {
			t.Fatalf("%s must be refused, got %d", name, w.Code)
		}
	}
	// deactivating also closes the sale
	w, out = planCall(t, h, c, "PATCH", "plans/live30", pre(`"is_active":false`))
	if w.Code != 200 || out["is_active"] != false || out["checkout_enabled"] != false {
		t.Fatalf("deactivate: %d %v", w.Code, out)
	}
	if w, out := planCall(t, h, c, "PATCH", "plans/nope", pre(`"name":"x"`)); w.Code != 404 || errCode(out) != "PLAN_NOT_FOUND" {
		t.Fatalf("missing: %d %v", w.Code, out)
	}
	if len(repo.history) != 2 {
		t.Fatalf("only the two successful changes are in the history: %v", repo.history)
	}
}

func TestTheProtectedFreePlanCannotBeDeactivatedOrSold(t *testing.T) {
	h, repo, c := plansHandler(t)
	v := repo.plans["free"].UpdatedAt.Format(time.RFC3339Nano)
	for _, body := range []string{`"is_active":false`, `"checkout_enabled":true,"amount_vnd":5000,"live_minutes":5,"photo_units":0`} {
		if w, _ := planCall(t, h, c, "PATCH", "plans/free", `{"expected_updated_at":"`+v+`",`+body+`}`); w.Code != 422 {
			t.Fatalf("%s: %d", body, w.Code)
		}
	}
	// a month plan keeps its period
	if w, _ := planCall(t, h, c, "PATCH", "plans/free", `{"expected_updated_at":"`+v+`","validity_days":10}`); w.Code != 422 {
		t.Fatalf("validity of a month plan: %d", w.Code)
	}
}

func TestCreatePlanStartsInactiveWithCheckoutOffAndValidatesTheCode(t *testing.T) {
	h, repo, c := plansHandler(t)
	good := `{"code":"promo-7","name":"Promo 7","amount_vnd":99000,"validity_days":7,"live_minutes":20,"photo_units":10,"copy_entitlements_from":"live30"}`
	w, out := planCall(t, h, c, "POST", "plans", good)
	if w.Code != 201 || out["is_active"] != false || out["checkout_enabled"] != false || out["validity_seconds"].(float64) != 7*86400 || out["product_kind"] != "plan" {
		t.Fatalf("create: %d %v", w.Code, out)
	}
	if w, out := planCall(t, h, c, "POST", "plans", good); w.Code != 409 || errCode(out) != "PLAN_CODE_EXISTS" {
		t.Fatalf("duplicate: %d %v", w.Code, out)
	}
	for name, body := range map[string]string{
		"uppercase code": `{"code":"Promo","name":"x","amount_vnd":1,"validity_days":7}`,
		"digit first":    `{"code":"7promo","name":"x","amount_vnd":1,"validity_days":7}`,
		"one letter":     `{"code":"p","name":"x","amount_vnd":1,"validity_days":7}`,
		"no validity":    `{"code":"promo-8","name":"x","amount_vnd":1}`,
		"negative price": `{"code":"promo-8","name":"x","amount_vnd":-1,"validity_days":7}`,
		"bad copy code":  `{"code":"promo-8","name":"x","amount_vnd":1,"validity_days":7,"copy_entitlements_from":"BAD"}`,
		"no copy source": `{"code":"promo-8","name":"x","amount_vnd":1,"validity_days":7,"copy_entitlements_from":"ghost"}`,
		"cannot open":    `{"code":"promo-8","name":"x","amount_vnd":1,"validity_days":7,"checkout_enabled":true}`,
	} {
		if w, _ := planCall(t, h, c, "POST", "plans", body); w.Code < 400 || w.Code > 422 {
			t.Fatalf("%s must be refused, got %d", name, w.Code)
		}
	}
	if len(repo.history) != 1 {
		t.Fatalf("history: %v", repo.history)
	}
}

func TestPlanWritesShareTheOperatorWriteBudget(t *testing.T) {
	h, repo, c := plansHandler(t)
	v := repo.plans["live30"].UpdatedAt.Format(time.RFC3339Nano)
	for i := 0; i < creditWritePerMinute; i++ {
		v = repo.plans["live30"].UpdatedAt.Format(time.RFC3339Nano)
		if w, _ := planCall(t, h, c, "PATCH", "plans/live30", `{"expected_updated_at":"`+v+`","sort_order":`+strings.Repeat("1", 1)+`}`); w.Code != 200 {
			t.Fatalf("%d: %d", i, w.Code)
		}
	}
	v = repo.plans["live30"].UpdatedAt.Format(time.RFC3339Nano)
	if w, _ := planCall(t, h, c, "PATCH", "plans/live30", `{"expected_updated_at":"`+v+`","sort_order":2}`); w.Code != 429 {
		t.Fatalf("rate limit: %d", w.Code)
	}
}

func TestPlanActivationNeedsTheEntitlementKeysOfSellablePlans(t *testing.T) {
	h, repo, c := plansHandler(t)
	repo.required = []string{"studio", "avatars"}
	off := false
	// an inactive plan without entitlements: opening it (or only its sale) is refused, everything else is allowed
	p := repo.plans["live30"]
	p.IsActive, p.CheckoutEnabled, p.entitlementKeys = false, false, []string{"studio"}
	repo.plans["live30"] = p
	v := func() string { return repo.plans["live30"].UpdatedAt.Format(time.RFC3339Nano) }
	for _, body := range []string{`"is_active":true`, `"is_active":true,"checkout_enabled":true`} {
		w, out := planCall(t, h, c, "PATCH", "plans/live30", `{"expected_updated_at":"`+v()+`",`+body+`}`)
		if w.Code != 422 || errCode(out) != "PLAN_ENTITLEMENTS_REQUIRED" {
			t.Fatalf("%s: %d %v", body, w.Code, out)
		}
	}
	if w, _ := planCall(t, h, c, "PATCH", "plans/live30", `{"expected_updated_at":"`+v()+`","name":"Renamed"}`); w.Code != 200 {
		t.Fatalf("editing an inactive plan needs no entitlements: %d", w.Code)
	}
	p = repo.plans["live30"]
	p.entitlementKeys = []string{"avatars", "studio", "extra"}
	repo.plans["live30"] = p
	if w, _ := planCall(t, h, c, "PATCH", "plans/live30", `{"expected_updated_at":"`+v()+`","is_active":true,"checkout_enabled":true}`); w.Code != 200 {
		t.Fatalf("a plan with the required keys opens: %d", w.Code)
	}
	// closing never needs them
	if w, _ := planCall(t, h, c, "PATCH", "plans/live30", `{"expected_updated_at":"`+v()+`","is_active":`+map[bool]string{false: "false"}[off]+`}`); w.Code != 200 {
		t.Fatalf("deactivation: %d", w.Code)
	}
}

func TestAPlanInUseKeepsItsTierAndAPriceFloor(t *testing.T) {
	h, repo, c := plansHandler(t)
	v := func() string { return repo.plans["live30"].UpdatedAt.Format(time.RFC3339Nano) }
	patch := func(body string) (*httptest.ResponseRecorder, map[string]any) {
		h.writeStart = time.Time{}
		return planCall(t, h, c, "PATCH", "plans/live30", `{"expected_updated_at":"`+v()+`",`+body+`}`)
	}
	repo.inUse = map[string]bool{"live30": true}
	for body, field := range map[string]string{`"eligibility_rank":5`: "eligibility_rank", `"sort_order":99`: "sort_order", `"amount_vnd":0,"checkout_enabled":false`: "amount_vnd"} {
		w, out := patch(body)
		e, _ := out["error"].(map[string]any)
		if w.Code != 422 || errCode(out) != "PLAN_IN_USE_FIELD_LOCKED" || e["field"] != field {
			t.Fatalf("%s: %d %v", body, w.Code, out)
		}
	}
	for _, body := range []string{`"name":"New name"`, `"amount_vnd":259000`, `"photo_units":70`, `"is_featured":true`} {
		if w, out := patch(body); w.Code != 200 {
			t.Fatalf("%s is not locked: %d %v", body, w.Code, out)
		}
	}
	repo.inUse = nil // an unreferenced plan may change all of them
	if w, out := patch(`"eligibility_rank":5,"sort_order":99`); w.Code != 200 {
		t.Fatalf("unreferenced: %d %v", w.Code, out)
	}
}

func TestIdempotencyKeyReuseComparesTheWholeNormalizedRequest(t *testing.T) {
	future := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	later := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	base := func(extra string) string {
		return `{"tenant_id":"` + tenantA + `","wallet":"photo","action":"refund","units":50,"consume_key":"gen:1","ref":"order-1","reason":"refund generation"` + extra + `}`
	}
	grant := func(extra string) string {
		return `{"tenant_id":"` + tenantA + `","wallet":"photo","units":50,"expires_at":"` + future + `","reason":"goodwill credit"` + extra + `}`
	}
	trial := func(confirm string) string {
		return `{"tenant_id":"` + tenantA + `","trial":true,"reason":"first trial"` + confirm + `}`
	}
	type variant struct{ original, changed string }
	for name, v := range map[string]variant{
		"reason":          {base(""), strings.Replace(base(""), "refund generation", "other reason", 1)},
		"units":           {base(""), strings.Replace(base(""), `"units":50`, `"units":51`, 1)},
		"consume_key":     {base(""), strings.Replace(base(""), "gen:1", "gen:2", 1)},
		"ref":             {base(""), strings.Replace(base(""), "order-1", "order-2", 1)},
		"ref removed":     {base(""), strings.Replace(base(""), `"ref":"order-1",`, "", 1)},
		"action":          {base(""), strings.Replace(strings.Replace(base(""), `"action":"refund"`, `"action":"deduct"`, 1), `"consume_key":"gen:1",`, "", 1)},
		"wallet":          {base(""), `{"tenant_id":"` + tenantA + `","minutes":50,"reason":"refund generation"}`},
		"tenant":          {base(""), strings.Replace(base(""), tenantA, "33333333-3333-4333-8333-333333333333", 1)},
		"explicit expiry": {grant(""), strings.Replace(grant(""), future, later, 1)},
		"expiry added":    {strings.Replace(grant(""), `"expires_at":"`+future+`",`, "", 1), grant("")},
		"trial vs grant":  {trial(""), `{"tenant_id":"` + tenantA + `","minutes":10,"reason":"first trial"}`},
		"confirm flag":    {trial(""), trial(`,"confirm_duplicate_trial":true`)},
	} {
		h, _, _, c := walletHandler(t)
		key := uuid.NewString()
		if w := post(t, h, c, v.original, "Idempotency-Key", key); w.Code != 201 {
			t.Fatalf("%s: original: %d %s", name, w.Code, w.Body)
		}
		if w := post(t, h, c, v.original, "Idempotency-Key", key); w.Code != 200 {
			t.Fatalf("%s: an identical retry replays: %d %s", name, w.Code, w.Body)
		}
		if w := post(t, h, c, v.changed, "Idempotency-Key", key); w.Code != 409 || !strings.Contains(w.Body.String(), "IDEMPOTENCY_KEY_REUSED") {
			t.Fatalf("%s: a different request under the same key must be refused: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestATrialNeverTakesAnExplicitExpiry(t *testing.T) {
	h, repo, _, c := walletHandler(t)
	future := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	w := post(t, h, c, `{"tenant_id":"`+tenantA+`","trial":true,"expires_at":"`+future+`","reason":"trial with expiry"}`)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "TRIAL_EXPIRY_NOT_ALLOWED") || len(repo.specs) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	cmd := decodeCommand(t, post(t, h, c, `{"tenant_id":"`+tenantA+`","trial":true,"reason":"plain trial"}`))
	if cmd.ExpiresAt != nil || cmd.ValiditySeconds == nil || *cmd.ValiditySeconds != 7*86400 {
		t.Fatalf("the expiry is always derived at dispatch: %+v", cmd)
	}
}

func TestValidatePlanValidityBounds(t *testing.T) {
	secs := int64(86400)
	base := planView{Code: "promo-x", Name: "Promo", BillingPeriodUnit: "day", ValiditySeconds: &secs, SortOrder: 1}
	for days, ok := range map[int]bool{0: false, 1: true, 30: true, 365: true, 366: false} {
		p := base
		p.BillingPeriodCount = days
		if err := validatePlan(p); (err == nil) != ok {
			t.Errorf("validity %d: err=%v want ok=%v", days, err, ok)
		}
	}
	for name, mutate := range map[string]func(*planView){
		"uppercase code":  func(p *planView) { p.Code = "Promo" },
		"negative price":  func(p *planView) { p.AmountVND = -1 },
		"negative units":  func(p *planView) { p.PhotoUnits = -1 },
		"open without on": func(p *planView) { p.CheckoutEnabled = true },
	} {
		p := base
		p.BillingPeriodCount = 30
		mutate(&p)
		if validatePlan(p) == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
