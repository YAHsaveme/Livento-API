package main

import (
	"strings"
	"testing"
	"time"
)

func TestTenantAvatarCostVNDRevenueMargin(t *testing.T) {
	now := time.Now()
	q := businessQuery{From: now.Add(-time.Hour), To: now, Limit: 25}
	av := costGroup{Kind: costKindAvatar, Provider: "lemonslice", UsageSource: "measured", Events: 1, SecondsN: 1, Seconds: 600}
	plan := "live30"
	data := tenantCostData{Tenants: []tenantCostRow{
		{TenantID: "t1", PlanCode: &plan, Sessions: 1, EndedSessions: 1, LiveSeconds: 600, Groups: []costGroup{av}, RevenueVND: 249000},
		{TenantID: "t2", PlanCode: &plan, Sessions: 1, EndedSessions: 1, LiveSeconds: 60, Groups: nil},
	}}
	per, fx := 0.164, 26000.0
	card := &rateCard{Version: "v", Avatar: []avatarRate{{Provider: "lemonslice", PerMinuteUSD: &per}}}
	// No FX: USD is priced (10 min x 0.164), VND and margin stay unknown with a reason, never 0.
	res := computeTenantCosts(data, card, q)
	a := res.Tenants[0].Avatar
	if res.FX.Status != "not_configured" || a.Minutes == nil || *a.Minutes != 10 || *a.USD.Value != 1.64 ||
		a.VND.Availability != "unknown" || a.VND.Reason != "fx_rate_not_configured" || a.MarginPct.Availability != "unknown" {
		t.Fatalf("no fx: %+v %+v", res.FX, a)
	}
	card.UsdVnd = &fx
	res = computeTenantCosts(data, card, q)
	a = res.Tenants[0].Avatar // 1.64 USD x 26000 = 42640 VND; (249000-42640)/249000 = 82.88 %
	if res.FX.UsdVnd == nil || *res.FX.UsdVnd != fx || *a.VND.Value != 42640 || a.RevenueVND != 249000 || a.MarginPct.Value == nil || *a.MarginPct.Value != 82.88 {
		t.Fatalf("with fx: %+v", a)
	}
	// t2 has no avatar evidence: unknown, not zero.
	if b := res.Tenants[1].Avatar; b.USD.Availability != "unknown" || b.VND.Value != nil || b.MarginPct.Reason == "" {
		t.Fatalf("t2: %+v", b)
	}
	// Plan: one tenant without evidence makes USD partial, so VND and margin stay unknown; known minutes and revenue still sum.
	p := res.ByPlan[0].Avatar
	if p.USD.Availability != "partial" || p.KnownUSD == nil || *p.KnownUSD != 1.64 || p.VND.Value != nil || p.RevenueVND != 249000 || *p.Minutes != 10 {
		t.Fatalf("plan: %+v", p)
	}
}

func TestRateCardUsdVndValidation(t *testing.T) {
	for v, ok := range map[string]bool{"26000": true, "0": false, "-5": false, "0.5": false} {
		raw := `{"version":"v","llm":[],"tts":[],"avatar":[],"usd_vnd":` + v + `}`
		_, err := parseRateCard([]byte(raw))
		if (err == nil) != ok {
			t.Errorf("usd_vnd %s: err=%v", v, err)
		}
	}
	if _, err := parseRateCard([]byte(strings.TrimSpace(`{"version":"v","llm":[],"tts":[],"avatar":[]}`))); err != nil {
		t.Errorf("usd_vnd must stay optional: %v", err)
	}
}
