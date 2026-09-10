package config

import "testing"

func TestLoadAndNormalizeTopics(t *testing.T) {
	t.Setenv("ANALYTICS_CONSUMER_TOPICS", "stream.session.started, stream.session.started,ai.usage.reported")
	t.Setenv("ANALYTICS_RAW_RETENTION_DAYS", "0")

	cfg := Load()
	if got := cfg.NormalizedTopics(); len(got) != 2 || got[0] != "stream.session.started" || got[1] != "ai.usage.reported" {
		t.Fatalf("normalized topics = %#v", got)
	}
	if cfg.RawRetentionDays != 90 {
		t.Fatalf("raw retention = %d, want fallback 90", cfg.RawRetentionDays)
	}
}

func TestLoadRequiresClickHouseTLSInProduction(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("CLICKHOUSE_TLS_REQUIRED", "false")
	t.Setenv("CLICKHOUSE_TLS_CA_PEM", "private-ca")
	t.Setenv("CLICKHOUSE_TLS_SERVER_NAME", "data.livento.internal")

	cfg := Load()
	if !cfg.ClickHouseRequireTLS {
		t.Fatal("production ClickHouse must require TLS")
	}
	if cfg.ClickHouseTLSCACertPEM != "private-ca" || cfg.ClickHouseTLSServerName != "data.livento.internal" {
		t.Fatalf("Load() = %#v", cfg)
	}
}

func TestLoadWebTrafficUsesPrivacySafeDefaults(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	t.Setenv("ANALYTICS_WEB_TRAFFIC_ENABLED", "true")
	t.Setenv("ANALYTICS_WEB_TRAFFIC_TENANT_ID", "tenant-public")
	t.Setenv("ANALYTICS_WEB_TRAFFIC_ALLOWED_ORIGINS", "https://livento.vn")
	t.Setenv("ANALYTICS_WEB_TRAFFIC_VISITOR_HASH_SALT", "0123456789abcdef0123456789abcdef")
	t.Setenv("ANALYTICS_WEB_TRAFFIC_RATE_LIMIT_FAIL_CLOSED", "false")

	cfg := Load()
	if !cfg.WebTrafficEnabled || !cfg.WebTrafficSecureCookie || !cfg.WebTrafficRateLimitFailClosed {
		t.Fatalf("production web traffic config = %#v", cfg)
	}
	if cfg.WebTrafficCookieMaxAgeDays != 90 || cfg.WebTrafficMaxBodyBytes != 32<<10 {
		t.Fatalf("web traffic retention/body defaults = %#v", cfg)
	}
}
