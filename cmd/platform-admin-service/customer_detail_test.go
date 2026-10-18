package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

type detailProbe struct {
	*stubRepository
	calls int
	err   error
}

func (p *detailProbe) CustomerDetail(context.Context, string) (AdminCustomerDetail, error) {
	p.calls++
	return AdminCustomerDetail{Customer: AdminCustomer{ID: revealCustomer, Workspaces: []CustomerWorkspace{}}, Population: "registered_person", Usage: CustomerUsageSummary{Availability: "unknown", Reason: "customer_usage_projection_unavailable"}}, p.err
}

func TestTask3DetailHTTPValidationPrivacyAndAudit(t *testing.T) {
	for _, tc := range []string{"success", "invalid_id", "query", "audit_failure", "data_failure", "missing", "wrong_method"} {
		t.Run(tc, func(t *testing.T) {
			c := revealConfig(t, false)
			repo := &detailProbe{stubRepository: &stubRepository{}}
			path := adminPrefix + "customers/" + revealCustomer
			method := "GET"
			want := 200
			switch tc {
			case "invalid_id":
				path = adminPrefix + "customers/raw@example.test"
				want = 400
			case "query":
				path += "?region=HCM"
				want = 400
			case "audit_failure":
				repo.auditErr = errors.New("private")
				want = 503
			case "data_failure":
				repo.err = errors.New("private")
				want = 503
			case "missing":
				repo.err = errCustomerNotFound
				want = 404
			case "wrong_method":
				method = "POST"
				want = 404
			}
			w := request(newHandler(c, repo, time.Now), method, path, adminToken(t, c))
			if w.Code != want {
				t.Fatalf("got %d want %d: %s", w.Code, want, w.Body.String())
			}
			assertNoRawContact(t, w.Body.String())
			if tc == "success" {
				var out map[string]any
				if json.Unmarshal(w.Body.Bytes(), &out) != nil {
					t.Fatal("invalid JSON")
				}
				for _, key := range []string{"customer", "population", "account_state_updated_at", "payments", "livestreams", "usage", "support"} {
					if _, ok := out[key]; !ok {
						t.Errorf("missing safe detail context %s", key)
					}
				}
				if len(repo.audits) == 0 || repo.audits[0].Route != "customer-detail" || repo.audits[0].Outcome != "allowed" {
					t.Fatal("missing pre-read audit")
				}
			}
			if tc == "invalid_id" || tc == "query" || tc == "audit_failure" || tc == "wrong_method" {
				if repo.calls != 0 {
					t.Fatal("invalid request read customer")
				}
			}
		})
	}
}

func TestTask3AdminCommandsSeparateScopesAndDelegate(t *testing.T) {
	for _, kind := range []string{"profile", "state"} {
		for _, granted := range []bool{false, true} {
			t.Run(kind+fmt.Sprint(granted), func(t *testing.T) {
				calls := 0
				owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					if r.Header.Get("Authorization") == "" || r.Header.Get("Idempotency-Key") == "" {
						t.Error("delegation lost authenticated context")
					}
					w.Header().Set("Content-Type", "application/json")
					if kind == "profile" {
						_, _ = w.Write([]byte(`{"account_kind":"organization","organization_kind":"retail_shop","operating_scale":"micro","provenance":"operator_verified","version":1,"updated_at":"2026-10-16T00:00:00Z"}`))
					} else {
						_, _ = w.Write([]byte(`{"active":false,"updated_at":"2026-10-16T00:00:00Z"}`))
					}
				}))
				defer owner.Close()
				c := revealConfig(t, false)
				c.InternalServiceSecret = strings.Repeat("i", 40)
				c.CustomerBaseURL, c.AuthBaseURL = owner.URL, owner.URL
				if granted {
					if kind == "profile" {
						c.ProfileManageSubjects = map[string]bool{operatorSubject: true}
					} else {
						c.UserManageSubjects = map[string]bool{operatorSubject: true}
					}
				}
				path := adminPrefix + "workspaces/" + revealCustomer + "/business-profile"
				body := `{"account_kind":"organization","organization_kind":"retail_shop","operating_scale":"micro","provenance":"operator_verified","expected_version":0,"purpose":"classification_review"}`
				if kind == "state" {
					path = adminPrefix + "customers/" + revealCustomer + "/state"
					body = `{"active":false,"expected_updated_at":"2026-10-16T00:00:00Z","purpose":"account_security"}`
				}
				req := httptest.NewRequest("POST", path, strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+adminToken(t, c))
				req.Header.Set("Idempotency-Key", revealCase)
				w := httptest.NewRecorder()
				newHandler(c, &stubRepository{}, time.Now).ServeHTTP(w, req)
				want := 403
				if granted {
					want = 200
				}
				if w.Code != want {
					t.Fatalf("got %d want %d: %s", w.Code, want, w.Body.String())
				}
				if !granted && calls != 0 {
					t.Fatal("ungranted delegation")
				}
				if granted && calls != 1 {
					t.Fatal("missing owner delegation")
				}
			})
		}
	}
}

func TestTask3CustomerDetailScopeBoundary(t *testing.T) {
	c := revealConfig(t, false)
	c.ContactSubjects = nil
	h := newHandler(c, &stubRepository{}, time.Now)
	w := request(h, "GET", adminPrefix+"customers/"+revealCustomer, adminToken(t, c))
	if w.Code != 403 {
		t.Fatalf("detail must require masked-contact reader grant: got %d want 403: %s", w.Code, w.Body.String())
	}
}

func TestTask3ClassificationFilters(t *testing.T) {
	for _, qs := range []string{"account_kind=individual", "account_kind=organization&organization_kind=retail_shop&operating_scale=micro", "organization_kind=business", "operating_scale=unknown"} {
		v, _ := url.ParseQuery(qs)
		if _, err := parseBusinessQuery(v, time.Now()); err != nil {
			t.Errorf("valid classification filter %s rejected: %v", qs, err)
		}
	}
	for _, qs := range []string{"region=HCM", "activity=recent", "account_kind=company", "operating_scale=massive", "organization_kind=legal_company", "limit=101", "offset=10001", "search=" + strings.Repeat("a", 121)} {
		v, _ := url.ParseQuery(qs)
		if _, err := parseBusinessQuery(v, time.Now()); err == nil {
			t.Errorf("invalid/unsupported filter accepted: %s", qs)
		}
	}
}

func TestTask3MigrationContract(t *testing.T) {
	b, err := os.ReadFile("../../migrations/000071_customer_business_profiles.up.sql")
	if err != nil {
		t.Fatalf("missing migration 71 owning profile schema: %v", err)
	}
	s := string(b)
	for _, part := range []string{"customer_business_profiles", "tenant_id", "DEFAULT 'unknown'", "account_kind", "organization_kind", "operating_scale", "self_declared", "operator_verified", "imported_verified", "version", "CHECK", "REVOKE", "security_barrier", "customer_management_commands", "platform_admin_audit_append_only", "customer-detail", "customer-profile", "customer-state"} {
		if !strings.Contains(s, part) {
			t.Errorf("migration missing %s", part)
		}
	}
	b, err = os.ReadFile("../../migrations/000071_customer_business_profiles.down.sql")
	if err != nil {
		t.Fatalf("missing migration 71 down: %v", err)
	}
	if strings.Contains(strings.ToUpper(string(b)), "DROP TABLE") {
		t.Fatal("down must retain authoritative classification and immutable management evidence")
	}
}

func TestTask3MigrationOwnerTransitionContract(t *testing.T) {
	up := a2MigrationSQL(t, "000071_customer_business_profiles.up.sql")
	grant := strings.Index(up, "GRANT %I TO %I WITH SET TRUE")
	create := strings.Index(up, "CREATE OR REPLACE VIEW")
	if grant < 0 || grant > create {
		t.Error("non-superuser replay must acquire view-owner membership before replacing views")
	}
	down := a2MigrationSQL(t, "000071_customer_business_profiles.down.sql")
	for _, part := range []string{"GRANT %I TO %I WITH SET TRUE", "SET ROLE %I','", "REVOKE %I FROM %I"} {
		if part == "SET ROLE %I','" {
			part = "SET ROLE %I"
		}
		if !strings.Contains(down, part) {
			t.Errorf("rollback lacks controlled owner transition %s", part)
		}
	}
}

func TestTask3ManagementScopeOpenAPIParity(t *testing.T) {
	props := adminAPIRoot(t).at(t, "components", "schemas", "Me", "properties", "scopes", "items").value["enum"].([]any)
	seen := map[string]bool{}
	for _, v := range props {
		seen[v.(string)] = true
	}
	for _, scope := range []string{"admin.customers.manage_profile", "admin.users.manage"} {
		if !seen[scope] {
			t.Errorf("me contract missing management scope %s", scope)
		}
	}
}

func TestTask3ManagementScopesDenyByDefault(t *testing.T) {
	c := testConfig()
	for _, route := range []string{"customer-profile", "customer-state"} {
		if c.routeAllowed(operatorSubject, route) {
			t.Errorf("%s must deny without its explicit management grant", route)
		}
	}
}

func TestTask3DetailRedactsIncidentalContactAndRejectsOwnerSecrets(t *testing.T) {
	text := "Contact " + revealEmail + " or " + revealPhone
	w := httptest.NewRecorder()
	writeJSON(w, 200, AdminCustomerDetail{Customer: AdminCustomer{Name: &text, Workspaces: []CustomerWorkspace{{Name: text}}}})
	assertNoRawContact(t, w.Body.String())
	var out businessProfile
	if strictCommandResult([]byte(`{"account_kind":"unknown","password_hash":"private"}`), &out) == nil {
		t.Fatal("owner credential field accepted")
	}
}

func TestTask3DetailUsageUsesAuthoritativeActivityCoverage(t *testing.T) {
	now := time.Now().UTC()
	at := now.Add(-time.Hour)
	for _, available := range []bool{false, true} {
		c := revealConfig(t, false)
		analytics := &analyticsStub{activity: AnalyticsUserActivityReport{Availability: "unknown"}}
		if available {
			analytics.activity = AnalyticsUserActivityReport{Availability: "available", Items: []AnalyticsUserActivity{{UserID: revealCustomer, ActiveInWindow: boolPtr(true), LastActivityAt: &at}}}
		}
		repo := &detailProbe{stubRepository: &stubRepository{}}
		w := request(newHandler(c, repo, func() time.Time { return now }, withAnalytics(analytics)), "GET", adminPrefix+"customers/"+revealCustomer, adminToken(t, c))
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		var out struct {
			Usage struct {
				Availability   string `json:"availability"`
				ActiveInWindow *bool  `json:"active_in_window"`
			}
		}
		if json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("invalid detail")
		}
		if available && (out.Usage.Availability != "available" || out.Usage.ActiveInWindow == nil || !*out.Usage.ActiveInWindow) {
			t.Fatal("available per-user activity producer missing from usage summary")
		}
		if !available && out.Usage.ActiveInWindow != nil {
			t.Fatal("unknown usage fabricated false")
		}
	}
}
