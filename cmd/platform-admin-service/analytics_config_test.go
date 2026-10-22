package main

import (
	"strings"
	"testing"
)

func TestB6AnalyticsConfigFailsClosed(t *testing.T) {
	base := testConfig()
	base.Production = false
	base.AnalyticsBaseURL = ""
	base.AnalyticsInternalSecret = ""
	if err := base.validate(); err != nil {
		t.Fatalf("development without analytics must remain startable: %v", err)
	}

	prod := base
	prod.Production = true
	if err := prod.validate(); err == nil {
		t.Fatal("production analytics config omitted")
	}
	prod.AnalyticsBaseURL = "https://analytics.internal.example"
	prod.AnalyticsInternalSecret = strings.Repeat("a", 32)
	if err := prod.validate(); err != nil {
		t.Fatalf("valid production analytics config rejected: %v", err)
	}

	for _, mutate := range []func(*adminConfig){
		func(c *adminConfig) { c.AnalyticsInternalSecret = "short" },
		func(c *adminConfig) { c.AnalyticsInternalSecret = c.Secret },
		func(c *adminConfig) { c.AnalyticsInternalSecret = " " + strings.Repeat("a", 32) },
		func(c *adminConfig) { c.AnalyticsBaseURL = "http://public.example.com" },
		func(c *adminConfig) { c.AnalyticsBaseURL = "https://user:pass@example.com" },
		func(c *adminConfig) { c.AnalyticsBaseURL = "https://example.com/path" },
		func(c *adminConfig) { c.AnalyticsBaseURL = "https://example.com?token=x" },
	} {
		c := prod
		mutate(&c)
		if err := c.validate(); err == nil {
			t.Fatalf("unsafe config accepted: %+v", c)
		}
	}
	internal := prod
	internal.AnalyticsBaseURL = "http://analytics-service:8009"
	if err := internal.validate(); err != nil {
		t.Fatalf("approved internal service endpoint rejected: %v", err)
	}
}

func TestB6LoadConfigDoesNotTrimAnalyticsSecret(t *testing.T) {
	raw := " " + strings.Repeat("q", 32)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_ANALYTICS_INTERNAL_SECRET", raw)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_ANALYTICS_BASE_URL", "http://analytics-service:8009")
	cfg := loadConfig()
	if cfg.AnalyticsInternalSecret != raw {
		t.Fatalf("secret normalized before validation: len=%d want=%d", len(cfg.AnalyticsInternalSecret), len(raw))
	}
}

func TestB6ProductionCleartextInternalEndpointRequiresPort8009(t *testing.T) {
	if _, err := normalizeAnalyticsBaseURL("http://analytics-service", true); err == nil {
		t.Fatal("production cleartext endpoint without explicit approved port accepted")
	}
	if _, err := normalizeAnalyticsBaseURL("http://analytics-service:8009", true); err != nil {
		t.Fatalf("approved internal endpoint rejected: %v", err)
	}
}
