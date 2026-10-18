package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLatestRevenueContract(t *testing.T) {
	b, err := json.Marshal(AdminRevenueResult{})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"by_provider", "payment_operations"} {
		if _, ok := out[key]; !ok {
			t.Errorf("missing additive revenue field %s", key)
		}
	}
}

func TestLatestCommunicationsRoute(t *testing.T) {
	for _, tc := range []struct {
		method, query string
		want          int
	}{
		{"GET", "", 503}, // A repository without the capability must fail closed.
		{"POST", "", 404}, {"GET", "?provider=momo", 400},
		{"GET", "?plan=pro", 400}, {"GET", "?search=private", 400},
		{"GET", "?state=active", 400}, {"GET", "?account_kind=individual", 400},
		{"GET", "?from=bad", 400}, {"GET", "?bucket=day&bucket=week", 400},
	} {
		t.Run(tc.method+tc.query, func(t *testing.T) {
			c := testConfig()
			repo := &stubRepository{}
			h := newHandler(c, repo, time.Now)
			w := request(h, tc.method, adminPrefix+"operations/communications"+tc.query, adminToken(t, c))
			if w.Code != tc.want {
				t.Fatalf("got %d want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("missing no-store")
			}
			if len(repo.audits) == 0 || repo.audits[0].Route != "operations-communications" {
				t.Fatalf("wrong canonical audit route: %+v", repo.audits)
			}
		})
	}
}

func TestLatestOperationsMigrationPrivacyAndRollback(t *testing.T) {
	read := func(suffix string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "..", "migrations", "000074_platform_admin_latest_operations."+suffix+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	up, down := read("up"), read("down")
	for _, required := range []string{"security_barrier", "platform_admin_email_outbox_v1", "FOR SELECT", "SELECT(status,created_at)", "provider,credit_grant_status,settled_at,paid_after_expiry,last_reconciled_at", "operations-communications"} {
		if !strings.Contains(up, required) {
			t.Errorf("migration missing %s", required)
		}
	}
	for _, forbidden := range []string{"to_email", "recipient_user_id", "payload", "last_error", "dedupe_key", "provider_order_id", "provider_transaction_id", "checkout_url", "grant_key", "grant_reason", "DISABLE ROW LEVEL SECURITY", "BYPASSRLS"} {
		if strings.Contains(up, forbidden) {
			t.Errorf("migration exposes unsafe source %s", forbidden)
		}
	}
	for _, required := range []string{"DROP VIEW", "DROP POLICY", "REVOKE SELECT(status,created_at)", "platform_admin_email_outbox_v1", "platform_admin_revenue_v1"} {
		if !strings.Contains(down, required) {
			t.Errorf("rollback missing %s", required)
		}
	}
	if strings.Contains(down, "DROP TABLE") || strings.Contains(down, "DISABLE ROW LEVEL SECURITY") {
		t.Fatal("rollback changes source data/isolation")
	}
}

func TestLatestOperationsOpenAPI(t *testing.T) {
	paths := adminAPIRoot(t).at(t, "paths")
	op := paths.at(t, adminPrefix+"operations/communications", "get")
	if op.value["x-required-scope"] != scopeAnalyticsRead {
		t.Fatal("wrong communications scope")
	}
	props := op.at(t, "responses", "200", "content", "application/json", "schema", "properties")
	for _, key := range []string{"contract_version", "observed_at", "window", "time_zone", "email_outbox"} {
		props.at(t, key)
	}
	email := props.at(t, "email_outbox", "properties")
	for _, key := range []string{"pending", "sending", "sent", "dead", "cancelled", "oldest_pending_at", "oldest_dead_at"} {
		email.at(t, key)
	}
	revenue := paths.at(t, adminPrefix+"revenue", "get", "responses", "200", "content", "application/json", "schema", "properties")
	revenue.at(t, "by_provider")
	ops := revenue.at(t, "payment_operations", "properties")
	for _, key := range []string{"unsettled_orders", "credit_grant_pending", "credit_grant_failed", "paid_after_expiry", "reconciled_orders"} {
		ops.at(t, key)
	}
}

func TestLatestStageLogsCannotMeasureEndToEndLatency(t *testing.T) {
	found := false
	for _, spec := range catalog {
		if spec.id == "comment_to_speech_ms" {
			found = true
			if spec.availability != "unsupported" {
				t.Fatal("stage logs cannot measure delivered-speech latency")
			}
		}
	}
	if !found {
		t.Fatal("missing end-to-end gap")
	}
}
