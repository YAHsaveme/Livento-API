package main

import (
	"path/filepath"
	"testing"
)

func TestVendorRateCard20261022(t *testing.T) {
	c, err := loadRateCard(filepath.Join("..", "..", "config", "cost-rates", "2026-10-22.lemonslice-overage.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != "2026-10-22.1-lemonslice-overage" || len(c.LLM) != 1 || len(c.Avatar) != 1 || len(c.TTS) != 0 {
		t.Fatalf("unexpected card or unsupported GPU pricing: %+v", c)
	}
	// Runtime emits openai_compatible + the exact model, not the model vendor's name.
	qwen := costGroup{Kind: costKindLLM, Provider: "openai_compatible", Model: "qwen3.7-flash", UsageSource: "provider", Events: 1, InputN: 1, Input: 1_000_000, OutputN: 1, Output: 500_000}
	avatar := costGroup{Kind: costKindAvatar, Provider: "lemonslice", UsageSource: "measured", Events: 1, SecondsN: 1, Seconds: 600}
	// Hourly GPU rental cannot price characters or generated audio duration.
	tts := costGroup{Kind: costKindTTS, Provider: "remote_http", UsageSource: "measured", Events: 1, CharsN: 1, Chars: 1000, AudioN: 1, Audio: 60_000}
	for _, tc := range []struct {
		name, model, provider, llmReason string
		inputN                           int64
		known                            float64
	}{
		{"qwen", "qwen3.7-flash", "openai_compatible", "", 1, 1.995},
		{"gemini has no quote", "gemini-3.8-flash", "openai_compatible", "rate_not_configured", 1, 1.9},
		{"model alias is not a quote", "ag/qwen3.7-flash", "openai_compatible", "rate_not_configured", 1, 1.9},
		{"provider must match", "qwen3.7-flash", "other", "rate_not_configured", 1, 1.9},
		{"missing tokens", "qwen3.7-flash", "openai_compatible", "usage_missing", 0, 1.9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			llm := qwen
			llm.Model, llm.Provider, llm.InputN = tc.model, tc.provider, tc.inputN
			res := computeSessionCosts(sessionCostData{Sessions: []costSessionRow{session("s", &t1, llm, tts, avatar)}, Total: 1}, c, qry)
			s := res.Sessions[0]
			if res.Currency != "USD" || res.RatesVersion == nil || *res.RatesVersion != c.Version {
				t.Fatalf("currency/version: %+v", res)
			}
			if v := s.Kinds[costKindAvatar]; v.Availability != "available" || v.Value == nil || *v.Value != 1.9 {
				t.Fatalf("10 minutes at quoted overage rate: %+v", v)
			}
			llmValue := s.Kinds[costKindLLM]
			if tc.llmReason == "" {
				// $0.03 for 1M input + $0.065 for 0.5M output.
				if llmValue.Availability != "available" || llmValue.Value == nil || *llmValue.Value != 0.095 {
					t.Fatalf("Qwen price: %+v", llmValue)
				}
			} else if llmValue.Availability != "unknown" || llmValue.Value != nil || llmValue.Reason != tc.llmReason {
				t.Fatalf("unpriced/missing usage must stay unknown: %+v", llmValue)
			}
			for kind, reason := range map[string]string{costKindTTS: "rate_not_configured", costKindLiveKit: "livekit_usd_not_measured"} {
				if v := s.Kinds[kind]; v.Availability != "unknown" || v.Value != nil || v.Reason != reason {
					t.Fatalf("%s: %+v", kind, v)
				}
			}
			if s.TotalUSD.Availability != "partial" || s.TotalUSD.Value != nil || s.KnownUSD == nil || *s.KnownUSD != tc.known {
				t.Fatalf("partial session: %+v", s)
			}
			if res.Summary.TotalUSD.Availability != "partial" || res.Summary.TotalUSD.Value != nil || res.Summary.KnownUSD == nil || *res.Summary.KnownUSD != tc.known {
				t.Fatalf("partial summary: %+v", res.Summary)
			}
			if s.PerLiveMinuteUSD.Availability != "unknown" || res.Summary.Margin.Availability != "unknown" || res.Summary.Margin.Value != nil {
				t.Fatalf("incomplete total/margin must not become available: %+v", res.Summary)
			}
		})
	}
}

// The in-plan card: LemonSlice at the owner's effective in-plan rate (about $100 / 610 min), Qwen unchanged, FX 27500 VND/USD from the pricing workbook.
func TestVendorRateCard20261110InPlan(t *testing.T) {
	c, err := loadRateCard(filepath.Join("..", "..", "config", "cost-rates", "2026-11-10.lemonslice-plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != "2026-11-10.2-lemonslice-plan" || len(c.LLM) != 1 || len(c.TTS) != 0 || len(c.Avatar) != 1 || c.UsdVnd == nil || *c.UsdVnd != 27500 {
		t.Fatalf("unexpected card: %+v", c)
	}
	l, a := c.LLM[0], c.Avatar[0]
	if l.Provider != "openai_compatible" || l.Model != "qwen3.7-flash" || *l.InputPer1MUSD != 0.03 || *l.OutputPer1MUSD != 0.13 ||
		a.Provider != "lemonslice" || *a.PerMinuteUSD != 0.164 {
		t.Fatalf("unexpected prices: %+v %+v", l, a)
	}
	av := costGroup{Kind: costKindAvatar, Provider: "lemonslice", UsageSource: "measured", Events: 1, SecondsN: 1, Seconds: 600}
	if v, why := priceGroup(c, av); why != "" || usd(v) != 1.64 {
		t.Fatalf("10 minutes at the in-plan rate: %v %q", v, why)
	}
	// $1.64 x 27500 = 45,100 VND; margin against 249,000 VND revenue = (249000-45100)/249000 = 81.89 %.
	row := tenantCostRow{TenantID: "t", Sessions: 1, EndedSessions: 1, LiveSeconds: 600, Groups: []costGroup{av}, RevenueVND: 249000}
	got := computeTenantCosts(tenantCostData{Tenants: []tenantCostRow{row}}, c, businessQuery{Limit: 25}).Tenants[0].Avatar
	if got.VND.Value == nil || *got.VND.Value != 45100 || got.MarginPct.Value == nil || *got.MarginPct.Value != 81.89 {
		t.Fatalf("VND/margin: %+v", got)
	}
}
