package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The recent-orders route fails closed, refuses every unsupported input, audits before it would read, and never
// carries a customer identifier or provider reference.
func TestRevenueOrdersRoute(t *testing.T) {
	for _, tc := range []struct {
		method, query string
		want          int
	}{
		{"GET", "", 503}, // a repository without the capability must fail closed
		{"GET", "?order_status=paid&credit_grant=failed", 503},
		{"GET", "?time_basis=paid_at", 503},
		{"GET", "?time_basis=created_at", 503},
		{"GET", "?time_basis=invalid", 400},
		{"GET", "?time_basis=", 400},
		{"GET", "?time_basis=paid_at&time_basis=created_at", 400},
		{"POST", "", 404},
		{"GET", "?order_status=refunded", 400},
		{"GET", "?credit_grant=maybe", 400},
		{"GET", "?order_status=", 400},
		{"GET", "?order_status=paid&order_status=failed", 400},
		{"GET", "?credit_grant=failed&credit_grant=none", 400},
		{"GET", "?plan=pro", 400}, {"GET", "?search=private", 400}, {"GET", "?state=active", 400},
		{"GET", "?account_kind=individual", 400}, {"GET", "?provider=momo", 400},
		{"GET", "?from=bad", 400}, {"GET", "?limit=101", 400}, {"GET", "?offset=10001", 400},
	} {
		t.Run(tc.method+tc.query, func(t *testing.T) {
			c := testConfig()
			repo := &stubRepository{}
			h := newHandler(c, repo, time.Now)
			w := request(h, tc.method, adminPrefix+"revenue/orders"+tc.query, adminToken(t, c))
			if w.Code != tc.want {
				t.Fatalf("got %d want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("missing no-store")
			}
			if tc.method == "GET" && len(repo.audits) == 0 {
				t.Fatal("the request left no audit row")
			}
			if tc.want == 200 || tc.want == 503 && len(repo.audits) > 0 {
				if repo.audits[0].Route != "revenue-orders" {
					t.Fatalf("audit route %q", repo.audits[0].Route)
				}
			}
		})
	}
}

func TestRevenueOrderJSONHasNoCustomerIdentifierOrProviderReference(t *testing.T) {
	b, err := json.Marshal(AdminRevenueOrder{})
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"customer_id", "user_id", "provider_order_id", "checkout", "grant_key", "email\""} {
		if strings.Contains(string(b), forbidden) {
			t.Fatalf("order JSON must not contain %q: %s", forbidden, b)
		}
	}
	if !strings.Contains(string(b), "customer_email_masked") {
		t.Fatal("masked customer email missing")
	}
}
