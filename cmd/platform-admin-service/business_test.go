package main

import (
	"testing"
)

func TestBusinessEstimatesRequireConfiguredInputs(t *testing.T) {
	observed := []metric{businessValue("credit_usage_minutes_gross", "minutes", "fixture", 10), businessValue("successful_lives", "count", "fixture", 2), businessValue("live_credit_minutes_used", "minutes", "fixture", -1)}
	c := testConfig()
	check := func() dashboard { return dashboard{Metrics: configuredBusiness(c, observed)} }
	for _, id := range []string{"credit_minute_price", "low_balance_threshold", "estimated_cost_per_live_minute", "estimated_cost_per_successful_live", "estimated_margin"} {
		wantBusinessUnknown(t, check(), id)
	}
	c.CostInputs = map[string]string{"lemonslice_over_cap": "0", "llm": "0", "gpu": "0", "livekit": "0"}
	c.CreditPrice = "1"
	c.LowBalanceThreshold = "0"
	wantValue(t, check(), "estimated_cost_per_live_minute", 0)
	wantValue(t, check(), "estimated_cost_per_successful_live", 0)
	wantValue(t, check(), "estimated_margin", -1)
	wantValue(t, check(), "low_balance_threshold", 0)
	delete(c.CostInputs, "gpu")
	wantBusinessUnknown(t, check(), "estimated_margin")
	wantBusinessUnknown(t, check(), "estimated_cost_per_live_minute")
	c.CostInputs["gpu"] = "1e308"
	c.CostInputs["livekit"] = "1e308"
	wantBusinessUnknown(t, check(), "estimated_cost_per_live_minute")
	c.CostInputs["gpu"] = "1e308"
	c.CostInputs["livekit"] = "0"
	wantBusinessUnknown(t, check(), "estimated_cost_per_successful_live")
	wantBusinessUnknown(t, check(), "estimated_margin")
	// No successful execution denominator cannot be interpreted as zero cost.
	c.CostInputs["gpu"] = "0"
	observed[1] = businessValue("successful_lives", "count", "fixture", 0)
	wantBusinessUnknown(t, check(), "estimated_cost_per_successful_live")
}

func TestBusinessOperatorInputsHaveNoDefaults(t *testing.T) {
	for _, key := range []string{"LIVENTO_PLATFORM_ADMIN_CREDIT_PRICE_USD_PER_MINUTE", "LIVENTO_PLATFORM_ADMIN_LOW_BALANCE_THRESHOLD_MINUTES"} {
		t.Setenv(key, "")
	}
	c := loadConfig()
	if c.CreditPrice != "" || c.LowBalanceThreshold != "" {
		t.Fatal("business input received implicit default")
	}
	for _, bad := range []string{"-1", "NaN", "+Inf", "text"} {
		c = testConfig()
		c.CreditPrice = bad
		if c.validate() == nil {
			t.Fatalf("invalid price accepted: %s", bad)
		}
		c = testConfig()
		c.LowBalanceThreshold = bad
		if c.validate() == nil {
			t.Fatalf("invalid threshold accepted: %s", bad)
		}
	}
}
