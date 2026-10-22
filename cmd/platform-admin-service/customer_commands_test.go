package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTask3CommandGuardsBeforeDelegation(t *testing.T) {
	body := `{"account_kind":"organization","organization_kind":"retail_shop","operating_scale":"micro","provenance":"operator_verified","expected_version":0,"purpose":"classification_review"}`
	for _, tc := range []string{"enum", "precondition", "purpose", "credential", "read_only", "missing_key", "query", "invalid_id", "wrong_method", "audit_failure", "revoked", "session_failure", "merchant"} {
		t.Run(tc, func(t *testing.T) {
			calls := 0
			owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(500) }))
			defer owner.Close()
			cfg := testConfig()
			cfg.ProfileManageSubjects = map[string]bool{operatorSubject: true}
			cfg.CustomerBaseURL = owner.URL
			path := adminPrefix + "workspaces/" + revealCustomer + "/business-profile"
			payload := body
			key := revealCase
			method := "POST"
			want := 400
			repo := &stubRepository{}
			sessions := newMemorySessions()
			token, session, err := startSession(t.Context(), sessions, cfg, operatorSubject, 5*time.Minute, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			switch tc {
			case "enum":
				payload = strings.Replace(body, `"micro"`, `"guessed"`, 1)
			case "precondition":
				payload = strings.Replace(body, `"expected_version":0,`, "", 1)
			case "purpose":
				payload = strings.Replace(body, `"classification_review"`, `""`, 1)
			case "credential":
				payload = strings.TrimSuffix(body, "}") + `,"password":"private"}`
			case "read_only":
				payload = strings.TrimSuffix(body, "}") + `,"version":0}`
			case "missing_key":
				key = ""
			case "query":
				path += "?email=private@example.test"
			case "invalid_id":
				path = strings.Replace(path, revealCustomer, "not-a-uuid", 1)
			case "wrong_method":
				method = "PUT"
				want = 404
			case "audit_failure":
				repo.auditErr = errors.New("private")
				want = 503
			case "revoked":
				_ = sessions.RevokeSession(t.Context(), session.JTI, operatorSubject, time.Now())
				want = 401
			case "session_failure":
				sessions.err = errors.New("private")
				want = 503
			case "merchant":
				token = merchantToken(t, cfg, "owner")
				want = 403
			}
			req := httptest.NewRequest(method, path, strings.NewReader(payload))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Idempotency-Key", key)
			w := httptest.NewRecorder()
			newHandler(cfg, repo, time.Now, withSessions(sessions)).ServeHTTP(w, req)
			if w.Code != want || calls != 0 {
				t.Fatalf("got %d want %d owner calls=%d body=%s", w.Code, want, calls, w.Body.String())
			}
		})
	}
}

func TestTask3CommandOwnerErrorsNeverForwardPrivateBodies(t *testing.T) {
	for _, status := range []int{200, 302, 400, 401, 403, 404, 409, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Location", "http://untrusted.invalid/secret")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"password_hash":"private","email":"` + revealEmail + `"}`))
			}))
			defer owner.Close()
			cfg := testConfig()
			cfg.UserManageSubjects = map[string]bool{operatorSubject: true}
			cfg.AuthBaseURL = owner.URL
			req := httptest.NewRequest("POST", adminPrefix+"customers/"+revealCustomer+"/state", strings.NewReader(`{"active":false,"expected_updated_at":"2026-10-16T00:00:00Z","purpose":"account_security"}`))
			req.Header.Set("Authorization", "Bearer "+adminToken(t, cfg))
			req.Header.Set("Idempotency-Key", revealCase)
			w := httptest.NewRecorder()
			newHandler(cfg, &stubRepository{}, time.Now).ServeHTTP(w, req)
			want := status
			if status == 200 || status == 302 || status == 500 {
				want = 503
			}
			if w.Code != want || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "password_hash") {
				t.Fatalf("owner response unsafe: %d %s", w.Code, w.Body.String())
			}
			assertNoRawContact(t, w.Body.String())
		})
	}
}
