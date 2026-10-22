package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This inventory protects the integration boundary: removing a route must not
// silently turn a known, protected Admin capability into an unknown endpoint.
// Authentication uses the real handler and the same dedicated operator token
// used by the service tests; database reads are isolated at the repository edge.
func TestCanonicalAdminBaselineRoutes(t *testing.T) {
	for _, tc := range []struct{ method, route string }{
		{"GET", "me"}, {"POST", "logout"}, {"GET", "fx"},
		{"GET", "overview"}, {"GET", "users"}, {"GET", "revenue"},
		{"GET", "merchants"}, {"GET", "audit-security"},
		{"GET", "feedback/summary"}, {"GET", "feedback"}, {"GET", "survey-contacts"},
		{"GET", "analytics/web"}, {"GET", "analytics/studio"},
		{"GET", "analytics/realtime"}, {"GET", "analytics/geography"}, {"GET", "data-quality"},
		{"GET", "operations/communications"},
	} {
		t.Run(tc.route, func(t *testing.T) {
			c := testConfig()
			h := newHandler(c, &stubRepository{}, time.Now)
			w := request(h, tc.method, adminPrefix+tc.route, adminToken(t, c))
			if w.Code == 404 || strings.Contains(w.Body.String(), "PLATFORM_ADMIN_ROUTE_UNAVAILABLE") {
				t.Fatalf("canonical Admin capability %s %s is absent: %d %s", tc.method, tc.route, w.Code, w.Body.String())
			}
		})
	}
}

// Inventory schema semantics rather than accepting empty placeholder migrations.
// The ported PostgreSQL suites additionally execute these constraints and grants.
func TestCanonicalAdminBaselineMigrationContracts(t *testing.T) {
	for _, tc := range []struct{ version, contract string }{
		{"000053", "platform_authoring_policy"}, {"000054", "payos"},
		{"000055", "platform_admin_credit_commands"}, {"000056", "reconcile_requested_at"},
		{"000057", "tenant_profile"}, {"000058", "idx_stream_sessions_history"},
		{"000059", "email_outbox"},
		{"000060", "product_kind"},
		{"000061", "customer_contact_profiles"}, {"000062", "security_barrier"},
		{"000063", "audit-security"}, {"000064", "analytics-geography"},
		{"000065", "customer_feedback"}, {"000066", "platform_admin_feedback"},
		{"000067", "feedback-summary"}, {"000068", "survey-contacts"},
		{"000069", "phone_verified_at"}, {"000070", "UPDATE (revoked_at)"},
		{"000071", "platform_admin_contact_disclosure_audit"}, {"000072", "customer_business_profiles"},
		{"000073", "platform_admin_business_executions_v1"}, {"000074", "customer_support_cases"},
		{"000075", "platform_admin_email_outbox_v1"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			files, err := filepath.Glob(filepath.Join("..", "..", "migrations", tc.version+"_*.up.sql"))
			if err != nil {
				t.Fatal(err)
			}
			if len(files) != 1 {
				t.Fatalf("migration %s must have one canonical definition, got %d", tc.version, len(files))
			}
			b, err := os.ReadFile(files[0])
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), tc.contract) {
				t.Fatalf("migration %s lacks required schema contract %q", tc.version, tc.contract)
			}
		})
	}
}

func TestCanonicalAdminBaselineSplitContracts(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi", "platform-admin.openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, domain := range []string{"business", "foundations", "analytics", "feedback"} {
		if !strings.Contains(string(b), "platform-admin-"+domain+".openapi.yaml#/") {
			t.Errorf("root OpenAPI does not resolve the %s domain contract", domain)
		}
	}
}
