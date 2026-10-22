package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const goodCard = `{"version":"2026-10-20.1",
 "llm":[{"provider":"openai","model":"gpt-x","input_per_1m_usd":2,"output_per_1m_usd":8}],
 "tts":[{"provider":"selfhost","per_audio_second_usd":0.001},{"provider":"hosted","per_1k_chars_usd":0.3}],
 "avatar":[{"provider":"lemonslice","per_minute_usd":0.5}]}`

func card(t *testing.T) *rateCard {
	t.Helper()
	c, err := parseRateCard([]byte(goodCard))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRateCardIsStrict(t *testing.T) {
	for name, raw := range map[string]string{
		"unknown field":         `{"version":"v","vnd_per_usd":25000}`,
		"livekit is not priced": `{"version":"v","livekit":{"per_participant_minute_usd":1}}`,
		"missing version":       `{"llm":[]}`,
		"trailing data":         `{"version":"v"} {}`,
		"negative price":        `{"version":"v","avatar":[{"provider":"a","per_minute_usd":-1}]}`,
		"absurd price":          `{"version":"v","avatar":[{"provider":"a","per_minute_usd":1e9}]}`,
		"duplicate llm":         `{"version":"v","llm":[{"provider":"a","model":"m","input_per_1m_usd":1,"output_per_1m_usd":1},{"provider":"a","model":"m","input_per_1m_usd":2,"output_per_1m_usd":2}]}`,
		"tts both units":        `{"version":"v","tts":[{"provider":"a","per_1k_chars_usd":1,"per_audio_second_usd":1}]}`,
		"tts no unit":           `{"version":"v","tts":[{"provider":"a"}]}`,
		"empty provider":        `{"version":"v","avatar":[{"provider":"","per_minute_usd":1}]}`,
		"not json":              `price list`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseRateCard([]byte(raw)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if _, err := parseRateCard([]byte(`{"version":"empty"}`)); err != nil {
		t.Fatalf("an empty card is valid (every price unknown): %v", err)
	}
	if c, err := loadRateCard(""); c != nil || err != nil {
		t.Fatalf("no file means no prices: %v %v", c, err)
	}
	if _, err := loadRateCard(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Fatal("a configured but unreadable file must fail startup")
	}
	file := filepath.Join(t.TempDir(), "rates.json")
	if err := os.WriteFile(file, []byte(goodCard), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := loadRateCard(file); err != nil || c.Version != "2026-10-20.1" {
		t.Fatalf("load: %v %v", c, err)
	}
	cfg := testConfig()
	cfg.CostRatesError = os.ErrInvalid
	if cfg.validate() == nil {
		t.Fatal("an invalid rate card must fail configuration validation")
	}
}

func TestRateCardRequiresExplicitPrices(t *testing.T) {
	for _, raw := range []string{
		`{"version":"v","llm":[{"provider":"a","model":"m","input_per_1m_usd":0}]}`,
		`{"version":"v","llm":[{"provider":"a","model":"m","output_per_1m_usd":0}]}`,
		`{"version":"v","llm":[{"provider":"a","model":"m","input_per_1m_usd":null,"output_per_1m_usd":0}]}`,
		`{"version":"v","avatar":[{"provider":"a"}]}`,
		`{"version":"v","avatar":[{"provider":"a","per_minute_usd":null}]}`,
	} {
		if _, err := parseRateCard([]byte(raw)); err == nil {
			t.Fatalf("missing price accepted: %s", raw)
		}
	}
	if _, err := parseRateCard([]byte(`{"version":"v","llm":[{"provider":"a","model":"m","input_per_1m_usd":0,"output_per_1m_usd":0}],"avatar":[{"provider":"a","per_minute_usd":0}]}`)); err != nil {
		t.Fatal(err)
	}
}

var (
	t0   = time.Date(2026, 10, 20, 1, 0, 0, 0, time.UTC)
	t1   = t0.Add(10 * time.Minute)
	qry  = businessQuery{From: t0.Add(-time.Hour), To: t1.Add(time.Hour), Limit: 25, ObservedAt: t1.Add(time.Hour)}
	llmG = costGroup{Kind: "LLM", Provider: "openai", Model: "gpt-x", UsageSource: "provider", Events: 2, InputN: 2, Input: 1_000_000, OutputN: 2, Output: 500_000}
	ttsG = costGroup{Kind: "TTS", Provider: "selfhost", UsageSource: "measured", Events: 3, AudioN: 3, Audio: 120_000}
	avaG = costGroup{Kind: "AVATAR", Provider: "lemonslice", UsageSource: "measured", Events: 10, SecondsN: 10, Seconds: 600}
)

func session(id string, end *time.Time, groups ...costGroup) costSessionRow {
	return costSessionRow{TenantID: "10000000-0000-4000-8000-000000000001", StreamSessionID: id, StartedAt: t0, EndedAt: end, Groups: groups}
}

func TestCostsAreUnknownNeverZeroWhenSourcesAreMissing(t *testing.T) {
	// No rate card at all: quantities are shown, every price and total is unknown.
	res := computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("s1", &t1, llmG, ttsG, avaG)}, Total: 1}, nil, qry)
	if res.RatesVersion != nil || res.Currency != "USD" {
		t.Fatalf("rates_version must be null without a card: %+v", res)
	}
	s := res.Sessions[0]
	for _, kind := range costKinds {
		kv := s.Kinds[kind]
		if kv.Availability != "unknown" || kv.Value != nil {
			t.Fatalf("%s without a card must be unknown/null, got %+v", kind, kv.adminMeasuredValue)
		}
	}
	if s.Kinds["LLM"].Reason != "rate_not_configured" || s.Kinds["LLM"].Quantities.Events != 2 || *s.Kinds["LLM"].Quantities.InputTokens != 1_000_000 {
		t.Fatalf("LLM quantities stay visible while the price is unknown: %+v", s.Kinds["LLM"])
	}
	if s.TotalUSD.Availability != "unknown" || s.KnownUSD != nil || s.TotalUSD.Value != nil {
		t.Fatalf("total: %+v known=%v", s.TotalUSD, s.KnownUSD)
	}

	// A session with no evidence at all: unknown for every kind, never a zero, not even in the summary.
	res = computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("s2", &t1)}, Total: 1}, card(t), qry)
	for _, kind := range costKinds {
		if kv := res.Sessions[0].Kinds[kind]; kv.Availability != "unknown" || kv.Value != nil || kv.Quantities.Events != 0 {
			t.Fatalf("%s with no evidence: %+v", kind, kv)
		}
	}
	if res.Sessions[0].Kinds["LLM"].Reason != "no_cost_evidence" || res.Summary.TotalUSD.Value != nil || res.Summary.KnownUSD != nil {
		t.Fatalf("no evidence: %+v", res.Summary)
	}
	body, _ := json.Marshal(res.Sessions[0].Kinds["TTS"])
	if strings.Contains(string(body), `"value":0`) {
		t.Fatalf("missing evidence serialized as zero: %s", body)
	}

	// The provider reported no tokens for one call: the kind is unknown (usage_missing), not a smaller sum.
	missing := llmG
	missing.InputN, missing.OutputN, missing.UsageSource = 1, 1, "provider,unknown"
	res = computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("s3", &t1, missing)}, Total: 1}, card(t), qry)
	if kv := res.Sessions[0].Kinds["LLM"]; kv.Availability != "unknown" || kv.Reason != "usage_missing" || kv.Quantities.InputTokens != nil || kv.Value != nil {
		t.Fatalf("missing token counts: %+v", kv)
	}

	// A model with no price is unknown even though other models are priced.
	other := llmG
	other.Model = "gpt-unpriced"
	res = computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("s4", &t1, llmG, other)}, Total: 1}, card(t), qry)
	if kv := res.Sessions[0].Kinds["LLM"]; kv.Availability != "unknown" || kv.Reason != "rate_not_configured" {
		t.Fatalf("one unpriced group poisons the kind: %+v", kv)
	}
}

func TestCostsPartialTotalsAndMargin(t *testing.T) {
	end := t1
	res := computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("s1", &end, llmG, ttsG, avaG)}, Total: 1}, card(t), qry)
	s := res.Sessions[0]
	// LLM: 1M*2/1M + 0.5M*8/1M = 2 + 4; TTS: 120 s * 0.001; AVATAR: 10 min * 0.5.
	if v := s.Kinds["LLM"]; v.Availability != "available" || *v.Value != 6 {
		t.Fatalf("LLM: %+v", v)
	}
	if v := s.Kinds["TTS"]; v.Availability != "available" || *v.Value != 0.12 {
		t.Fatalf("TTS: %+v", v)
	}
	if v := s.Kinds["AVATAR"]; v.Availability != "available" || *v.Value != 5 {
		t.Fatalf("AVATAR: %+v", v)
	}
	if v := s.Kinds["LIVEKIT"]; v.Availability != "unknown" || v.Reason != "livekit_usd_not_measured" || v.Value != nil {
		t.Fatalf("LiveKit USD must always be unknown: %+v", v)
	}
	if s.TotalUSD.Availability != "partial" || s.TotalUSD.Value != nil || s.KnownUSD == nil || *s.KnownUSD != 11.12 {
		t.Fatalf("total must be partial with the known part kept apart: %+v known=%v", s.TotalUSD, s.KnownUSD)
	}
	if len(s.MissingKinds) != 1 || s.MissingKinds[0] != "LIVEKIT" {
		t.Fatalf("missing kinds: %v", s.MissingKinds)
	}
	if s.PerLiveMinuteUSD.Availability != "unknown" || s.LiveSeconds.Availability != "available" || *s.LiveSeconds.Value != 600 {
		t.Fatalf("per live minute needs a complete total: %+v live=%+v", s.PerLiveMinuteUSD, s.LiveSeconds)
	}
	if res.Summary.Margin.Availability != "unknown" || res.Summary.Margin.Reason != "plan_price_basis_not_configured" || res.Summary.Margin.Value != nil {
		t.Fatalf("margin: %+v", res.Summary.Margin)
	}
	if res.RatesVersion == nil || *res.RatesVersion != "2026-10-20.1" {
		t.Fatalf("rates_version: %v", res.RatesVersion)
	}
	// A measured zero is a zero (and only a measured one).
	zero := avaG
	zero.Seconds = 0
	zr := computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("z", &end, zero)}, Total: 1}, card(t), qry)
	if v := zr.Sessions[0].Kinds["AVATAR"]; v.Availability != "available" || v.Value == nil || *v.Value != 0 {
		t.Fatalf("a measured zero stays zero: %+v", v)
	}
	// The all-available path exists for the day LiveKit is measured: it adds, it does not guess.
	all, known := combine([]adminMeasuredValue{measured(1), measured(2.5)}, "x")
	if all.Availability != "available" || *all.Value != 3.5 || *known != 3.5 {
		t.Fatalf("combine: %+v", all)
	}
}

func TestCostsTwoParallelSessionsAddUpAndStaySeparate(t *testing.T) {
	end := t1
	unpriced := llmG
	unpriced.Model = "gpt-unpriced"
	a := session("11111111-1111-4111-8111-111111111111", &end, llmG, avaG)
	b := session("22222222-2222-4222-8222-222222222222", &end, llmG, avaG)
	b.TenantID = "10000000-0000-4000-8000-000000000002"
	res := computeSessionCosts(sessionCostData{Sessions: []costSessionRow{a, b}, Total: 2}, card(t), qry)
	if res.Summary.Sessions != 2 || *res.Summary.KnownUSD != 22 {
		t.Fatalf("two sessions of 6+5 each: %+v known=%v", res.Summary, res.Summary.KnownUSD)
	}
	if res.Sessions[0].TenantID == res.Sessions[1].TenantID || *res.Sessions[0].KnownUSD != 11 || *res.Sessions[1].KnownUSD != 11 {
		t.Fatalf("sessions must not mix: %+v %+v", res.Sessions[0], res.Sessions[1])
	}
	if v := res.Summary.ByKind["LLM"]; v.Availability != "available" || *v.Value != 12 {
		t.Fatalf("by-kind LLM across both sessions: %+v", v)
	}
	// One of the two sessions has an unpriced model: the kind summary is partial and carries no value.
	c := session("33333333-3333-4333-8333-333333333333", &end, unpriced, avaG)
	res = computeSessionCosts(sessionCostData{Sessions: []costSessionRow{a, c}, Total: 5}, card(t), qry)
	if v := res.Summary.ByKind["LLM"]; v.Availability != "partial" || v.Value != nil {
		t.Fatalf("by-kind LLM must be partial: %+v", v)
	}
	if v := res.Summary.ByKind["AVATAR"]; v.Availability != "available" || *v.Value != 10 {
		t.Fatalf("by-kind AVATAR: %+v", v)
	}
	if res.NextOffset == nil || *res.NextOffset != 2 || res.Total != 5 {
		t.Fatalf("paging: total=%d next=%v", res.Total, res.NextOffset)
	}
}

func TestCostsLiveSecondsAreUnknownUntilTheSessionEnds(t *testing.T) {
	res := computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("s", nil, avaG)}}, card(t), qry)
	if v := res.Sessions[0].LiveSeconds; v.Availability != "unknown" || v.Reason != "session_not_ended" || v.Value != nil {
		t.Fatalf("open session: %+v", v)
	}
	before := t0.Add(-time.Minute)
	res = computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("s", &before, avaG)}}, card(t), qry)
	if v := res.Sessions[0].LiveSeconds; v.Availability != "unknown" || v.Reason != "invalid_session_times" {
		t.Fatalf("end before start: %+v", v)
	}
}

type costsStub struct {
	*stubRepository
	data  sessionCostData
	reads int
}

func (s *costsStub) AdminSessionCosts(ctx context.Context, q businessQuery) (sessionCostData, error) {
	s.reads++
	return s.data, s.stubRepository.businessRead(ctx, "costs-sessions", q)
}

func TestCostsSessionsRoute(t *testing.T) {
	now := time.Now().UTC()
	win := "from=" + now.Add(-2*time.Hour).Format(time.RFC3339) + "&to=" + now.Format(time.RFC3339)
	for _, tc := range []struct {
		name, method, query string
		want                int
		reads               int
	}{
		{"ok", "GET", "?" + win + "&limit=10&offset=0", 200, 1},
		{"defaults", "GET", "", 200, 1},
		{"post", "POST", "", 404, 0},
		{"bucket is not accepted", "GET", "?bucket=day", 400, 0},
		{"plan filter", "GET", "?plan=pro", 400, 0},
		{"tenant filter", "GET", "?tenant_id=10000000-0000-4000-8000-000000000001", 400, 0},
		{"search", "GET", "?search=x", 400, 0},
		{"state", "GET", "?state=active", 400, 0},
		{"account kind", "GET", "?account_kind=individual", 400, 0},
		{"organization kind", "GET", "?organization_kind=other", 400, 0},
		{"operating scale", "GET", "?operating_scale=solo", 400, 0},
		{"order status", "GET", "?order_status=paid", 400, 0},
		{"credit grant", "GET", "?credit_grant=failed", 400, 0},
		{"bucket with window", "GET", "?" + win + "&bucket=month", 400, 0},
		{"repeated key", "GET", "?limit=5&limit=6", 400, 0},
		{"empty key", "GET", "?limit=", 400, 0},
		{"limit too large", "GET", "?limit=101", 400, 0},
		{"window over 31 days", "GET", "?from=" + now.Add(-32*24*time.Hour).Format(time.RFC3339) + "&to=" + now.Format(time.RFC3339), 400, 0},
		{"31 days is allowed", "GET", "?from=" + now.Add(-31*24*time.Hour).Format(time.RFC3339) + "&to=" + now.Format(time.RFC3339), 200, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testConfig()
			c.CostRates = card(t)
			repo := &costsStub{stubRepository: &stubRepository{}, data: sessionCostData{Sessions: []costSessionRow{session("s1", &t1, llmG, avaG)}, Total: 1}}
			h := newHandler(c, repo, time.Now)
			w := request(h, tc.method, adminPrefix+"costs/sessions"+tc.query, adminToken(t, c))
			if w.Code != tc.want || repo.reads != tc.reads {
				t.Fatalf("got %d reads=%d want %d reads=%d: %s", w.Code, repo.reads, tc.want, tc.reads, w.Body.String())
			}
			if tc.method == "GET" {
				if len(repo.audits) == 0 || repo.audits[0].Route != "costs-sessions" {
					t.Fatalf("audit: %+v", repo.audits)
				}
				if tc.want == 200 && repo.audits[0].Outcome != "allowed" {
					t.Fatalf("a read is audited as allowed before it runs: %+v", repo.audits)
				}
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("missing no-store")
				}
			}
			if tc.want == 200 {
				var got AdminSessionCostsResult
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Currency != "USD" || len(got.Sessions) != 1 || *got.RatesVersion != "2026-10-20.1" {
					t.Fatalf("body: %v %s", err, w.Body.String())
				}
			}
		})
	}
	// A repository without the capability fails closed, after the audit row.
	c := testConfig()
	repo := &stubRepository{}
	w := request(newHandler(c, repo, time.Now), "GET", adminPrefix+"costs/sessions", adminToken(t, c))
	if w.Code != 503 || len(repo.audits) == 0 || repo.audits[0].Route != "costs-sessions" {
		t.Fatalf("fail closed: %d %+v", w.Code, repo.audits)
	}
}

func TestSessionCostJSONNeverCarriesIdentifiersOfTheEvidence(t *testing.T) {
	b, err := json.Marshal(computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("s", &t1, llmG)}}, card(t), qry))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"cost_key", "event_id", "runtime_session", "generation", "content_hash"} {
		if strings.Contains(string(b), forbidden) {
			t.Fatalf("response must not carry %q: %s", forbidden, b)
		}
	}
}
