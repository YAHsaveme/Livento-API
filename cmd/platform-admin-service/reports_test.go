package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Mirrors of the owner's refund answers, used only to prove the OpenAPI schema covers every field the owner returns.
type OrderCancelResultDoc struct {
	OrderID  string `json:"order_id"`
	Status   string `json:"status"`
	Replayed bool   `json:"replayed"`
}
type orderRefundPartDoc struct {
	Granted     int64  `json:"granted"`
	Recovered   *int64 `json:"recovered"`
	Unrecovered *int64 `json:"unrecovered"`
}
type OrderRefundResultDoc struct {
	OrderID           string             `json:"order_id"`
	State             string             `json:"state"`
	AmountVND         int64              `json:"amount_vnd"`
	Reason            string             `json:"reason"`
	Operator          string             `json:"operator"`
	ProviderReference *string            `json:"provider_reference"`
	RequestedAt       time.Time          `json:"requested_at"`
	CompletedAt       *time.Time         `json:"completed_at"`
	Partial           bool               `json:"partial_clawback"`
	Minutes           orderRefundPartDoc `json:"minutes_ms"`
	Photo             orderRefundPartDoc `json:"photo_units"`
	Video             orderRefundPartDoc `json:"video_units"`
	Replayed          bool               `json:"replayed"`
}

type reportsStub struct {
	stubRepository
	rows AuditRowsResult
	last auditRowsQuery
}

func (s *reportsStub) AdminRevenuePlans(context.Context, businessQuery) (RevenuePlansResult, error) {
	return RevenuePlansResult{Items: []RevenuePlanRow{}}, nil
}
func (s *reportsStub) AdminTenantCostData(context.Context, businessQuery) (tenantCostData, error) {
	return tenantCostData{}, nil
}
func (s *reportsStub) AdminCostRateUsage(context.Context, businessQuery) ([]rateUsage, error) {
	return nil, nil
}
func (s *reportsStub) AdminAuditRows(_ context.Context, q auditRowsQuery) (AuditRowsResult, error) {
	s.last = q
	return s.rows, nil
}

func postBody(h http.Handler, path, token, body string) *httptest.ResponseRecorder {
	// Each call is a fresh minute for the 10-writes-per-minute budget (that budget has its own test).
	if hh, ok := h.(*handler); ok {
		hh.mu.Lock()
		hh.writeStart = time.Time{}
		hh.mu.Unlock()
	}
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestReportsRouteTable(t *testing.T) {
	order := "11111111-1111-4111-8111-111111111111"
	for path, want := range map[string]string{
		"revenue/plans": revenuePlansRoute, "costs/tenants": costsTenantsRoute, "costs/rates": costsRatesRoute, "audit/rows": auditRowsRoute,
		"orders/" + order + "/cancel": orderCmdRoute, "orders/" + order + "/refund": orderCmdRoute,
		"orders/x/refund": "", "orders/" + order: "", "orders/" + order + "/refund/": "", "revenue": "", "costs/sessions": "", "audit/rows/1": "",
	} {
		if got := reportsRouteOf(adminPrefix+path, "GET"); got != want {
			t.Errorf("%s: %q want %q", path, got, want)
		}
	}
}

func TestPlanFiltersAreClosed(t *testing.T) {
	ok := url.Values{"plan_code": {"pro"}, "product_kind": {"topup"}, "from": {"x"}}
	code, kind, err := takePlanFilters(ok)
	if err != nil || code != "pro" || kind != "topup" || ok.Has("plan_code") || !ok.Has("from") {
		t.Fatalf("%v %v %v", code, kind, err)
	}
	for _, bad := range []url.Values{{"product_kind": {"gift"}}, {"plan_code": {""}}, {"plan_code": {"a", "b"}}, {"plan_code": {strings.Repeat("x", 121)}}} {
		if _, _, err := takePlanFilters(bad); err == nil {
			t.Errorf("%v must be refused", bad)
		}
	}
}

func TestTenantCostsKeepUnknownAndPartialNeverZero(t *testing.T) {
	now := time.Now()
	q := businessQuery{From: now.Add(-time.Hour), To: now, Limit: 25}
	llm := costGroup{Kind: costKindLLM, Provider: "p", Model: "m", UsageSource: "provider", Events: 2, InputN: 2, Input: 1_000_000, OutputN: 2, Output: 1_000_000}
	tts := costGroup{Kind: costKindTTS, Provider: "tts-x", UsageSource: "provider", Events: 1, CharsN: 1, Chars: 1000}
	plan := "pro"
	data := tenantCostData{Tenants: []tenantCostRow{
		{TenantID: "t1", PlanCode: &plan, Sessions: 2, EndedSessions: 2, LiveSeconds: 120, Groups: []costGroup{llm}},
		{TenantID: "t2", Sessions: 1, EndedSessions: 0, Groups: []costGroup{llm, tts}},
	}}
	// Empty rate card: nothing can be priced, so nothing is 0.
	none := computeTenantCosts(data, nil, q)
	for _, tc := range none.Tenants {
		if tc.TotalUSD.Availability != "unknown" || tc.KnownUSD != nil || tc.TotalUSD.Value != nil {
			t.Fatalf("no rate card must be unknown, got %+v", tc.TotalUSD)
		}
	}
	if none.Summary.TotalUSD.Availability != "unknown" || none.Summary.KnownUSD != nil || none.RatesVersion != nil {
		t.Fatalf("summary: %+v", none.Summary)
	}
	in, out := 2.0, 4.0
	card := &rateCard{Version: "v1", LLM: []llmRate{{Provider: "p", Model: "m", InputPer1MUSD: &in, OutputPer1MUSD: &out}}}
	got := computeTenantCosts(data, card, q)
	if got.Total != 2 || got.RatesVersion == nil || *got.RatesVersion != "v1" {
		t.Fatalf("%+v", got)
	}
	by := map[string]TenantCost{}
	for _, tc := range got.Tenants {
		by[tc.TenantID] = tc
	}
	// LLM priced (2+4), but TTS/AVATAR/LIVEKIT have no price or evidence: the tenant total is partial with a known part, not a sum over gaps.
	if t1 := by["t1"]; t1.KnownUSD == nil || *t1.KnownUSD != 6 || t1.TotalUSD.Availability != "partial" || t1.LiveSeconds.Availability != "available" {
		t.Fatalf("t1: %+v", t1)
	}
	if t2 := by["t2"]; t2.LiveSeconds.Availability != "unknown" || t2.Kinds[costKindTTS].Availability != "unknown" {
		t.Fatalf("t2: %+v", t2)
	}
	plans := map[string]PlanCost{}
	for _, p := range got.ByPlan {
		plans[p.PlanCode] = p
	}
	if len(plans) != 2 || plans["pro"].Tenants != 1 || plans["none"].Tenants != 1 || plans["pro"].Sessions != 2 {
		t.Fatalf("by plan: %+v", got.ByPlan)
	}
	// Paging: largest known spend first, limit and offset honoured, next_offset set.
	q.Limit = 1
	page := computeTenantCosts(data, card, q)
	if len(page.Tenants) != 1 || page.Tenants[0].TenantID != "t1" || page.NextOffset == nil || *page.NextOffset != 1 || page.Total != 2 {
		t.Fatalf("page: %+v", page)
	}
}

func TestRateCoverageNamesWhatIsMissing(t *testing.T) {
	q := businessQuery{From: time.Now().Add(-time.Hour), To: time.Now()}
	usage := []rateUsage{{costKindLLM, "p", "m", 3}, {costKindLLM, "p", "other", 1}, {costKindTTS, "tts-x", "", 2}, {costKindAvatar, "av", "", 1}}
	in, out, per := 1.0, 1.0, 0.1
	card := &rateCard{Version: "v2", LLM: []llmRate{{Provider: "p", Model: "m", InputPer1MUSD: &in, OutputPer1MUSD: &out}}, Avatar: []avatarRate{{Provider: "av", PerMinuteUSD: &per}}}
	res := computeRateCoverage(usage, card, q)
	if res.Missing != 2 || !res.Configured || len(res.Entries) != 4 {
		t.Fatalf("%+v", res)
	}
	for _, e := range res.Entries {
		switch e.Model + e.Provider {
		case "mp", "av":
			if !e.Priced || len(e.Needs) != 0 || len(e.Template) != 0 {
				t.Fatalf("priced entry: %+v", e)
			}
		case "otherp":
			if e.Priced || len(e.Needs) != 2 || e.Template["input_per_1m_usd"] != nil || e.Template["model"] != "other" {
				t.Fatalf("missing llm: %+v", e)
			}
		default:
			if e.Priced || e.Template["provider"] != "tts-x" {
				t.Fatalf("missing tts: %+v", e)
			}
		}
	}
	if none := computeRateCoverage(usage, nil, q); none.Configured || none.Missing != 4 || none.RatesVersion != nil {
		t.Fatalf("no card: %+v", none)
	}
	b, _ := json.Marshal(res)
	if strings.Contains(strings.ToLower(string(b)), "secret") || strings.Contains(string(b), "/") {
		t.Fatalf("coverage must not expose paths or secrets: %s", b)
	}
}

func TestAuditRowsQueryBounds(t *testing.T) {
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	op := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	good, err := parseAuditRows(url.Values{"subject_id": {op}, "route": {"plans"}, "outcome": {"denied"}, "limit": {"100"}}, now, nil)
	if err != nil || good.Operator != op || good.Limit != 100 || good.To.Sub(good.From) != 24*time.Hour {
		t.Fatalf("%+v %v", good, err)
	}
	if _, err := parseAuditRows(url.Values{"operator": {op}, "subject_id": {"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}}, now, nil); err == nil {
		t.Fatal("operator and subject_id must agree")
	}
	for _, bad := range []url.Values{{"operator": {"not-a-uuid"}}, {"route": {"Bad Route"}}, {"outcome": {"maybe"}}, {"limit": {"101"}}, {"offset": {"10001"}},
		{"limit": {"0"}}, {"x": {"1"}}, {"from": {"2025-01-01T00:00:00Z"}}, {"to": {"2026-12-31T00:00:00Z"}}, {"route": {""}}} {
		if _, err := parseAuditRows(bad, now, nil); err == nil {
			t.Errorf("%v must be refused", bad)
		}
	}
}

func TestReportsRoutesFailClosedAndAudit(t *testing.T) {
	for _, tc := range []struct {
		path string
		want int
	}{
		{"revenue/plans?plan_code=pro&product_kind=plan", 200}, {"revenue/plans?product_kind=gift", 400}, {"revenue/plans?limit=5", 400},
		{"revenue/plans?from=2025-01-01T00:00:00Z&to=2026-11-08T00:00:00Z", 400},                                           // above 366 days
		{"costs/tenants?limit=10&offset=0", 200}, {"costs/tenants?from=2026-09-01T00:00:00Z&to=2026-11-01T00:00:00Z", 400}, // above 31 days
		{"costs/tenants?plan_code=x", 400}, {"costs/rates", 200}, {"costs/rates?limit=1", 400},
		{"audit/rows?outcome=denied&limit=5", 200}, {"audit/rows?outcome=zzz", 400},
	} {
		t.Run(tc.path, func(t *testing.T) {
			c := testConfig()
			repo := &reportsStub{rows: AuditRowsResult{Items: []AuditRow{}}}
			h := newHandler(c, repo, time.Now)
			w := request(h, "GET", adminPrefix+tc.path, adminToken(t, c))
			if w.Code != tc.want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("got %d (%s)", w.Code, w.Body.String())
			}
			if len(repo.audits) == 0 {
				t.Fatal("no audit row")
			}
			wantOutcome := "allowed"
			if tc.want == 400 {
				wantOutcome = "invalid_request"
			}
			wantRoute := map[string]string{"revenue/plans": revenuePlansRoute, "costs/tenants": costsTenantsRoute, "costs/rates": costsRatesRoute, "audit/rows": auditRowsRoute}[strings.SplitN(tc.path, "?", 2)[0]]
			if last := repo.audits[len(repo.audits)-1]; last.Outcome != wantOutcome || last.Route != wantRoute {
				t.Fatalf("audit %+v want route %s", last, wantRoute)
			}
		})
	}
	// A repository without the capability fails closed after the audit row.
	c := testConfig()
	plain := &stubRepository{}
	if w := request(newHandler(c, plain, time.Now), "GET", adminPrefix+"costs/rates", adminToken(t, c)); w.Code != 503 || len(plain.audits) < 2 {
		t.Fatalf("no reader: %d %d", w.Code, len(plain.audits))
	}
	// An audit failure stops the read.
	broken := &reportsStub{}
	broken.auditErr = context.DeadlineExceeded
	if w := request(newHandler(c, broken, time.Now), "GET", adminPrefix+"audit/rows", adminToken(t, c)); w.Code != 503 || broken.last.Limit != 0 {
		t.Fatalf("audit failure must fail closed: %d", w.Code)
	}
}

func TestOrderCommandsForwardToTheOwnerAndMapErrors(t *testing.T) {
	order := "11111111-1111-4111-8111-111111111111"
	var gotPath, gotOperator, gotSecret, gotBody string
	status, reply := 200, `{"success":true,"data":{"order_id":"`+order+`","state":"refunded","partial_clawback":true}}`
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotPath, gotOperator, gotSecret, gotBody = r.URL.Path, r.Header.Get("X-Livento-Operator"), r.Header.Get("X-Livento-Internal-Secret"), string(b)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	defer owner.Close()
	c := testConfig()
	c.CustomerBaseURL = owner.URL
	repo := &stubRepository{}
	h := newHandler(c, repo, time.Now)
	tok := adminToken(t, c)
	w := postBody(h, adminPrefix+"orders/"+order+"/refund", tok, `{"amount_vnd":100000,"reason":" khach yeu cau ","provider_reference":"BANK-1"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "partial_clawback") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if gotPath != "/internal/v1/admin/orders/"+order+"/refund" || gotOperator != operatorSubject || gotSecret != c.InternalServiceSecret ||
		!strings.Contains(gotBody, `"reason":"khach yeu cau"`) || !strings.Contains(gotBody, `"provider_reference":"BANK-1"`) {
		t.Fatalf("forwarded: %s %s %s", gotPath, gotOperator, gotBody)
	}
	if len(repo.audits) == 0 || repo.audits[len(repo.audits)-1].Route != orderCmdRoute || repo.audits[len(repo.audits)-1].Outcome != "allowed" {
		t.Fatalf("audit %+v", repo.audits)
	}
	if w := postBody(h, adminPrefix+"orders/"+order+"/cancel", tok, `{"reason":"x"}`); w.Code != 200 || gotPath != "/internal/v1/admin/orders/"+order+"/cancel" {
		t.Fatalf("cancel %d", w.Code)
	}
	for _, tc := range []struct {
		status int
		body   string
		want   int
		code   string
	}{
		{409, `{"error":{"code":"TENANT_LIVE_SESSION_ACTIVE"}}`, 409, "TENANT_LIVE_SESSION_ACTIVE"}, {422, `{"error":{"code":"REFUND_AMOUNT_MUST_EQUAL_ORDER"}}`, 422, "REFUND_AMOUNT_MUST_EQUAL_ORDER"},
		{409, `{"error":{"code":"ORDER_NOT_PAID"}}`, 409, "ORDER_NOT_PAID"}, {409, `{"error":{"code":"ORDER_GRANT_UNSETTLED"}}`, 409, "ORDER_GRANT_UNSETTLED"},
		{409, `{"error":{"code":"REFUND_UNITS_ALREADY_USED"}}`, 409, "REFUND_UNITS_ALREADY_USED"}, {409, `{"error":{"code":"REFUND_MEDIA_ORDER_OPEN"}}`, 409, "REFUND_MEDIA_ORDER_OPEN"},
		{422, `{"error":{"code":"REFUND_OVERRIDE_REASON_REQUIRED"}}`, 422, "REFUND_OVERRIDE_REASON_REQUIRED"},
		{409, `{"error":{"code":"SOMETHING_ELSE"}}`, 503, "ORDER_COMMANDS_UNAVAILABLE"}, {404, `{}`, 404, "ORDER_NOT_FOUND"}, {400, `{}`, 400, "ORDER_COMMAND_INVALID"},
		{503, `{"error":{"code":"REFUND_CLAWBACK_UNAVAILABLE"}}`, 503, "REFUND_CLAWBACK_UNAVAILABLE"}, {500, `{}`, 503, "ORDER_COMMANDS_UNAVAILABLE"},
	} {
		status, reply = tc.status, tc.body
		w := postBody(h, adminPrefix+"orders/"+order+"/refund", tok, `{"amount_vnd":1,"reason":"r"}`)
		if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("owner %d: got %d %s", tc.status, w.Code, w.Body.String())
		}
	}
	// A refusal by the owner leaves a "denied" audit row after the "allowed" one.
	status, reply = 409, `{"error":{"code":"REFUND_UNITS_ALREADY_USED"}}`
	before := len(repo.audits)
	postBody(h, adminPrefix+"orders/"+order+"/refund", tok, `{"amount_vnd":1,"reason":"r"}`)
	if len(repo.audits) != before+2 || repo.audits[before].Outcome != "allowed" || repo.audits[before+1].Outcome != "denied" || repo.audits[before+1].Route != orderCmdRoute {
		t.Fatalf("refusal must be audited: %+v", repo.audits[before:])
	}
	// The override travels to the owner only with a reason of 10+ characters.
	status, reply = 200, `{"success":true,"data":{"order_id":"`+order+`"}}`
	if w := postBody(h, adminPrefix+"orders/"+order+"/refund", tok, `{"amount_vnd":1,"reason":"too short","acknowledge_used_units":true}`); w.Code != 400 {
		t.Fatalf("short override reason: %d", w.Code)
	}
	if w := postBody(h, adminPrefix+"orders/"+order+"/refund", tok, `{"amount_vnd":1,"reason":"khach da dung mot phan","acknowledge_used_units":true}`); w.Code != 200 || !strings.Contains(gotBody, `"acknowledge_used_units":true`) {
		t.Fatalf("override: %d %s", w.Code, gotBody)
	}
	if w := postBody(h, adminPrefix+"orders/"+order+"/cancel", tok, `{"reason":"khach da dung mot phan","acknowledge_used_units":true}`); w.Code != 400 {
		t.Fatalf("cancel takes no override: %d", w.Code)
	}
	// Invalid commands never reach the owner and are audited as invalid_request.
	calls := gotBody
	gotBody = ""
	for _, body := range []string{`{}`, `{"reason":"r"}`, `{"amount_vnd":0,"reason":"r"}`, `{"amount_vnd":5,"reason":"bad\u0000"}`, `{"amount_vnd":5,"reason":"r","x":1}`,
		`{"amount_vnd":5,"reason":"r","provider_reference":""}`, `not json`} {
		if w := postBody(h, adminPrefix+"orders/"+order+"/refund", tok, body); w.Code != 400 {
			t.Fatalf("%s: %d", body, w.Code)
		}
	}
	if w := postBody(h, adminPrefix+"orders/"+order+"/cancel", tok, `{"reason":"r","amount_vnd":5}`); w.Code != 400 {
		t.Fatalf("cancel must not take an amount: %d", w.Code)
	}
	if gotBody != "" {
		t.Fatalf("an invalid command reached the owner (%s, before: %s)", gotBody, calls)
	}
	// Not configured: 404, nothing forwarded.
	c.CustomerBaseURL = ""
	if w := postBody(newHandler(c, &stubRepository{}, time.Now), adminPrefix+"orders/"+order+"/cancel", adminToken(t, c), `{"reason":"r"}`); w.Code != 404 {
		t.Fatalf("disabled: %d", w.Code)
	}
}
