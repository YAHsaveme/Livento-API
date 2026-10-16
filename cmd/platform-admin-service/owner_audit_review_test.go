package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type finalAuditProbe struct {
	*stubRepository
	failFinal bool
}

func (p *finalAuditProbe) Audit(ctx context.Context, a auditRecord) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if p.failFinal && len(p.audits) > 0 {
		return errors.New("private failure")
	}
	return p.stubRepository.Audit(ctx, a)
}

type auditBeforeResponse struct {
	*httptest.ResponseRecorder
	check func()
}

func (w *auditBeforeResponse) WriteHeader(status int) {
	w.check()
	w.ResponseRecorder.WriteHeader(status)
}

func TestTask3ReviewCommandFinalFailureAudit(t *testing.T) {
	for _, route := range []string{"customer-profile", "customer-state"} {
		for _, tc := range []struct {
			name    string
			status  int
			outcome string
		}{
			{"bad_request", 400, "invalid_request"}, {"unauthorized", 401, "denied"}, {"forbidden", 403, "denied"},
			{"missing", 404, "invalid_request"}, {"conflict", 409, "invalid_request"}, {"server", 500, "unavailable"},
			{"redirect", 302, "unavailable"}, {"contract", 200, "unavailable"}, {"timeout", 0, "unavailable"}, {"network", -1, "unavailable"},
		} {
			t.Run(route+"/"+tc.name, func(t *testing.T) {
				for _, failFinal := range []bool{false, true} {
					owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if tc.status == 0 {
							select {
							case <-r.Context().Done():
							case <-time.After(100 * time.Millisecond):
							}
							return
						}
						if tc.status == -1 {
							conn, _, _ := w.(http.Hijacker).Hijack()
							_ = conn.Close()
							return
						}
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte(`{"email":"private@example.test"}`))
					}))
					c := testConfig()
					c.CustomerBaseURL, c.AuthBaseURL = owner.URL, owner.URL
					p := &finalAuditProbe{stubRepository: &stubRepository{}, failFinal: failFinal}
					path, body := adminPrefix+"workspaces/"+revealCustomer+"/business-profile", `{"account_kind":"unknown","organization_kind":"unknown","operating_scale":"unknown","provenance":"unknown","expected_version":0,"purpose":"classification_review"}`
					if route == "customer-state" {
						path, body = adminPrefix+"customers/"+revealCustomer+"/state", `{"active":false,"expected_updated_at":"2026-10-16T00:00:00Z","purpose":"account_security"}`
					}
					r := httptest.NewRequest("POST", path, strings.NewReader(body))
					r.Header.Set("Idempotency-Key", revealCase)
					if tc.status == 0 {
						ctx, cancel := context.WithTimeout(r.Context(), 30*time.Millisecond)
						defer cancel()
						r = r.WithContext(ctx)
					}
					w := &auditBeforeResponse{ResponseRecorder: httptest.NewRecorder(), check: func() {
						if !failFinal && (len(p.audits) != 2 || p.audits[1].Outcome != tc.outcome) {
							t.Errorf("before response: audit=%+v want final %s", p.audits, tc.outcome)
						}
					}}
					newHandler(c, p, time.Now).serveCustomerCommand(w, r, operatorSubject, route)
					owner.Close()
					if failFinal && (w.Code != 503 || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")) {
						t.Errorf("final audit failure not closed: %d %s", w.Code, w.Body.String())
					}
					for _, a := range p.audits {
						if a.Subject != operatorSubject || a.Route != route || a.Query != nil || a.Count != 0 {
							t.Errorf("audit contains unexpected context: %+v", a)
						}
					}
				}
			})
		}
	}
}

func TestTask3ReviewDetailFinalFailureAudit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		outcome string
		status  int
	}{
		{"not_found", errCustomerNotFound, "invalid_request", 404}, {"store", errors.New("private@example.test"), "unavailable", 503},
	} {
		for _, failFinal := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "", true: "/audit_failure"}[failFinal], func(t *testing.T) {
				p := &finalAuditProbe{stubRepository: &stubRepository{}, failFinal: failFinal}
				adapter := &detailFinalAuditProbe{finalAuditProbe: p, detail: &detailProbe{stubRepository: p.stubRepository, err: tc.err}}
				w := &auditBeforeResponse{ResponseRecorder: httptest.NewRecorder(), check: func() {
					if !failFinal && (len(p.audits) != 2 || p.audits[1].Outcome != tc.outcome) {
						t.Errorf("audit before response=%+v want=%s", p.audits, tc.outcome)
					}
				}}
				r := httptest.NewRequest("GET", adminPrefix+"customers/"+revealCustomer, nil)
				newHandler(testConfig(), adapter, time.Now).serveCustomerDetail(w, r, operatorSubject, time.Now())
				if failFinal {
					if w.Code != 503 || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_AUDIT_UNAVAILABLE") {
						t.Fatalf("not fail closed: %d %s", w.Code, w.Body.String())
					}
				} else if w.Code != tc.status {
					t.Fatal(w.Code)
				}
			})
		}
	}
}

type detailFinalAuditProbe struct {
	*finalAuditProbe
	detail *detailProbe
}

func (p *detailFinalAuditProbe) CustomerDetail(ctx context.Context, id string) (AdminCustomerDetail, error) {
	return p.detail.CustomerDetail(ctx, id)
}
