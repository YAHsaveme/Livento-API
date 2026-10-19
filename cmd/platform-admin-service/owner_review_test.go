package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func ownerProductionConfig() adminConfig {
	c := testConfig()
	c.Production = true
	c.AnalyticsBaseURL = "http://analytics-service:8009"
	c.AnalyticsInternalSecret = strings.Repeat("N", 48)
	return c
}

func TestTask3ReviewOwnerInternalSecretConfig(t *testing.T) {
	for _, secret := range []string{"", strings.Repeat("i", 40)} {
		t.Setenv("LIVENTO_INTERNAL_SERVICE_SECRET", secret)
		c := loadConfig()
		c.Enabled, c.Production = true, true
		base := ownerProductionConfig()
		c.Secret, c.Issuer, c.Audience, c.Scope, c.ReadDSN, c.AuditDSN = base.Secret, base.Issuer, base.Audience, base.Scope, base.ReadDSN, base.AuditDSN
		c.Subjects, c.MerchantJWT = base.Subjects, base.MerchantJWT
		c.AnalyticsBaseURL, c.AnalyticsInternalSecret = base.AnalyticsBaseURL, base.AnalyticsInternalSecret
		c.CustomerBaseURL = "http://customer-service:8012"
		if err := c.validate(); (err == nil) != (secret != "") {
			t.Errorf("owner startup accepted=%v want=%v", err == nil, secret != "")
		}
	}
}

func TestTask3ReviewOwnerOutboundInternalHeader(t *testing.T) {
	secret := strings.Repeat("i", 40)
	t.Setenv("LIVENTO_INTERNAL_SERVICE_SECRET", secret)
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Livento-Internal-Secret") != secret {
			t.Error("outbound owner request missing internal service credential")
		}
		_, _ = w.Write([]byte(`{"active":false,"updated_at":"2026-10-16T00:00:00Z"}`))
	}))
	defer owner.Close()
	c := loadConfig()
	c.AuthBaseURL = owner.URL
	r := httptest.NewRequest("POST", adminPrefix+"customers/"+revealCustomer+"/state", strings.NewReader(`{"active":false,"expected_updated_at":"2026-10-16T00:00:00Z","purpose":"account_security"}`))
	r.Header.Set("Idempotency-Key", revealCase)
	w := httptest.NewRecorder()
	newHandler(c, &stubRepository{}, time.Now).serveCustomerCommand(w, r, operatorSubject, "customer-state")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
}

func TestTask3ReviewOwnerProductionOrigins(t *testing.T) {
	for _, owner := range []string{"customer", "auth"} {
		canonical := "http://customer-service:8012"
		if owner == "auth" {
			canonical = "http://auth-service:8001"
		}
		for _, origin := range []string{canonical, canonical + "/", "http://arbitrary:8012", "http://customer-service:8001", "http://auth-service:8012", "http://user@customer-service:8012", canonical + "?x=1", canonical + "?", canonical + "#", canonical + "#x", canonical + "/internal/..", canonical + "/%2f", "http://CUSTOMER-service:8012", "http://customer-service.:8012", "https://external.example", "http://analytics-service:8009"} {
			t.Run(owner+"/"+origin, func(t *testing.T) {
				c := ownerProductionConfig()
				if owner == "customer" {
					c.CustomerBaseURL = origin
				} else {
					c.AuthBaseURL = origin
				}
				err := c.validate()
				want := origin == canonical || origin == canonical+"/"
				if (err == nil) != want {
					t.Fatalf("accepted=%v want=%v error=%v", err == nil, want, err)
				}
			})
		}
	}
	if _, err := normalizeAnalyticsBaseURL("http://customer-service:8012", true); err == nil {
		t.Fatal("analytics policy weakened")
	}
}

func TestTask3ReviewOwnerProductionCommandOrigins(t *testing.T) {
	// Dial only the local fake owner while exercising the production origin policy.
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "business-profile") {
			_, _ = w.Write([]byte(`{"account_kind":"unknown","organization_kind":"unknown","operating_scale":"unknown","provenance":"unknown","version":1,"updated_at":"2026-10-16T00:00:00Z"}`))
		} else {
			_, _ = w.Write([]byte(`{"active":false,"updated_at":"2026-10-16T00:00:00Z"}`))
		}
	}))
	defer owner.Close()
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, strings.TrimPrefix(owner.URL, "http://"))
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original; transport.CloseIdleConnections() })
	for _, route := range []string{"customer-profile", "customer-state"} {
		c := ownerProductionConfig()
		c.CustomerBaseURL, c.AuthBaseURL = "http://customer-service:8012", "http://auth-service:8001"
		c.ProfileManageSubjects, c.UserManageSubjects = map[string]bool{operatorSubject: true}, map[string]bool{operatorSubject: true}
		path, body := adminPrefix+"workspaces/"+revealCustomer+"/business-profile", `{"account_kind":"unknown","organization_kind":"unknown","operating_scale":"unknown","provenance":"unknown","expected_version":0,"purpose":"classification_review"}`
		if route == "customer-state" {
			path, body = adminPrefix+"customers/"+revealCustomer+"/state", `{"active":false,"expected_updated_at":"2026-10-16T00:00:00Z","purpose":"account_security"}`
		}
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Idempotency-Key", revealCase)
		w := httptest.NewRecorder()
		h := newHandler(c, &stubRepository{}, time.Now)
		h.serveCustomerCommand(w, r, operatorSubject, route)
		if w.Code != 200 {
			t.Errorf("%s canonical command got %d: %s", route, w.Code, w.Body.String())
		}
	}
}

func TestTask3ReviewOwnerProductionCommandsRejectUnsafeOrigins(t *testing.T) {
	original := http.DefaultTransport
	transport := original.(*http.Transport).Clone()
	dials := 0
	transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
		dials++
		return nil, errors.New("unexpected owner dial")
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original; transport.CloseIdleConnections() })
	for _, route := range []string{"customer-profile", "customer-state"} {
		canonical := "http://customer-service:8012"
		if route == "customer-state" {
			canonical = "http://auth-service:8001"
		}
		for _, origin := range []string{"http://arbitrary:8012", "http://customer-service:8001", "http://auth-service:8012", "http://user@customer-service:8012", canonical + "?x=1", canonical + "?", canonical + "#", canonical + "#x", canonical + "/internal/..", canonical + "/%2f", "http://CUSTOMER-service:8012", "http://customer-service.:8012", "https://external.example", "http://analytics-service:8009"} {
			t.Run(route+"/"+origin, func(t *testing.T) {
				c := ownerProductionConfig()
				c.CustomerBaseURL, c.AuthBaseURL = origin, origin
				path, body := adminPrefix+"workspaces/"+revealCustomer+"/business-profile", `{"account_kind":"unknown","organization_kind":"unknown","operating_scale":"unknown","provenance":"unknown","expected_version":0,"purpose":"classification_review"}`
				if route == "customer-state" {
					path, body = adminPrefix+"customers/"+revealCustomer+"/state", `{"active":false,"expected_updated_at":"2026-10-16T00:00:00Z","purpose":"account_security"}`
				}
				r := httptest.NewRequest("POST", path, strings.NewReader(body))
				r.Header.Set("Idempotency-Key", revealCase)
				w := httptest.NewRecorder()
				newHandler(c, &stubRepository{}, time.Now).serveCustomerCommand(w, r, operatorSubject, route)
				if w.Code != 503 || dials != 0 {
					t.Fatalf("unsafe origin: status=%d dials=%d", w.Code, dials)
				}
			})
		}
	}
}
