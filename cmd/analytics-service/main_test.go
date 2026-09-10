package main

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	analyticsconfig "github.com/livento/livento/cmd/analytics-service/internal/config"
)

type fakePinger struct{ err error }

func (p fakePinger) PingContext(context.Context) error { return p.err }

func TestHealthAndReadinessEndpoints(t *testing.T) {
	router := buildRouter(analyticsconfig.Config{}, fakePinger{}, nil, nil, nil)
	for _, path := range []string{"/healthz", "/readyz"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, recorder.Code)
		}
	}
}

func TestClickHouseOptionsRequireVerifiedTLS(t *testing.T) {
	_, err := clickHouseOptions(analyticsconfig.Config{
		ClickHouseDSN:        "clickhouse://livento:secret@data.livento.internal:9440/livento_analytics",
		ClickHouseRequireTLS: true,
	})
	if err == nil || !strings.Contains(err.Error(), "does not set secure=true") {
		t.Fatalf("clickHouseOptions() error = %v, want TLS-required failure", err)
	}

	_, err = clickHouseOptions(analyticsconfig.Config{
		ClickHouseDSN:        "clickhouse://livento:secret@data.livento.internal:9440/livento_analytics?secure=true&skip_verify=true",
		ClickHouseRequireTLS: true,
	})
	if err == nil || !strings.Contains(err.Error(), "skip_verify is not allowed") {
		t.Fatalf("clickHouseOptions() error = %v, want skip_verify failure", err)
	}
}

func TestClickHouseOptionsConfigureTLS12AndServerName(t *testing.T) {
	options, err := clickHouseOptions(analyticsconfig.Config{
		ClickHouseDSN:           "clickhouse://livento:secret@data.livento.internal:9440/livento_analytics?secure=true",
		ClickHouseRequireTLS:    true,
		ClickHouseTLSServerName: "data.livento.internal",
	})
	if err != nil {
		t.Fatalf("clickHouseOptions() error = %v", err)
	}
	if options.TLS == nil || options.TLS.MinVersion != tls.VersionTLS12 {
		t.Fatal("ClickHouse client must enforce TLS 1.2 or newer")
	}
	if options.TLS.ServerName != "data.livento.internal" {
		t.Fatalf("TLS server name = %q", options.TLS.ServerName)
	}
}

func TestClickHouseOptionsRejectInvalidPrivateCA(t *testing.T) {
	_, err := clickHouseOptions(analyticsconfig.Config{
		ClickHouseDSN:          "clickhouse://livento:secret@data.livento.internal:9440/livento_analytics?secure=true",
		ClickHouseTLSCACertPEM: "not-a-certificate",
	})
	if err == nil || !strings.Contains(err.Error(), "contains no valid certificate") {
		t.Fatalf("clickHouseOptions() error = %v, want invalid CA failure", err)
	}
}

func TestValidateWebTrafficConfigRejectsUnsafeOrIncompleteSettings(t *testing.T) {
	base := analyticsconfig.Config{
		WebTrafficEnabled: true, WebTrafficTenantID: "tenant-public", WebTrafficSiteID: "livento-web",
		WebTrafficVisitorHashSalt: strings.Repeat("s", 32), WebTrafficAllowedOrigins: []string{"https://livento.vn"},
		WebTrafficRateLimitPerMinute: 120, WebTrafficMaxBodyBytes: 32 << 10,
	}
	if err := validateWebTrafficConfig(base); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	cases := []analyticsconfig.Config{
		func() analyticsconfig.Config { value := base; value.WebTrafficTenantID = ""; return value }(),
		func() analyticsconfig.Config { value := base; value.WebTrafficVisitorHashSalt = "short"; return value }(),
		func() analyticsconfig.Config {
			value := base
			value.WebTrafficAllowedOrigins = []string{"*"}
			return value
		}(),
		func() analyticsconfig.Config {
			value := base
			value.WebTrafficAllowedOrigins = []string{"https://livento.vn/path"}
			return value
		}(),
	}
	for index, cfg := range cases {
		if err := validateWebTrafficConfig(cfg); err == nil {
			t.Fatalf("case %d: expected validation error", index)
		}
	}
}
