package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/livento/livento/pkg/admincommand"
	"github.com/livento/livento/pkg/middleware"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestM4SupportDefaultDeny(t *testing.T) {
	cfg := testConfig()
	w := request(newHandler(cfg, &stubRepository{}, time.Now), "GET", adminPrefix+"support-cases", adminToken(t, cfg))
	if w.Code != 403 {
		t.Fatalf("support read must require dedicated grant: got %d want 403", w.Code)
	}
}

func TestM4SupportAuditAndRequestLogPrivacy(t *testing.T) {
	for name, path := range map[string]string{
		"detail":  adminPrefix + "support-cases/" + revealCase,
		"query":   adminPrefix + "support-cases?email=private@example.test&message=PRIVATE_SUPPORT_TEXT&token=PRIVATE_TOKEN",
		"command": adminPrefix + "support-cases/" + revealCase + "/commands",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig()
			cfg.SupportReadSubjects = map[string]bool{operatorSubject: true}
			cfg.SupportManageSubjects = map[string]bool{operatorSubject: true}
			p := &supportReadProbe{}
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			method := "GET"
			body := ""
			if strings.HasSuffix(path, "/commands") {
				method = "POST"
				body = `{"action":"create","requester_id":"` + revealCustomer + `","category":"support","priority":"normal","title":"PRIVATE_SUPPORT_TEXT","summary":"private@example.test +84901234567","purpose":"support_request"}`
			}
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+adminToken(t, cfg))
			r.Header.Set("Idempotency-Key", revealCustomer)
			w := httptest.NewRecorder()
			middleware.Logger(logger)(newHandler(cfg, p, time.Now)).ServeHTTP(w, r)
			want := 400
			if !strings.Contains(path, "?") && method == "GET" {
				want = 200
			}
			if w.Code != want {
				t.Fatalf("status=%d want=%d", w.Code, want)
			}
			if len(p.audits) != 1 {
				t.Fatalf("audit rows=%d want=1", len(p.audits))
			}
			for _, audit := range p.audits {
				if audit.Query != nil {
					t.Fatal("support audit contains query parameters")
				}
				raw, err := json.Marshal(audit)
				if err != nil {
					t.Fatal(err)
				}
				for _, secret := range []string{"private@example.test", "+84901234567", "PRIVATE_SUPPORT_TEXT", "PRIVATE_TOKEN", revealCase, revealCustomer} {
					if strings.Contains(string(raw), secret) {
						t.Fatal("support audit contains private input or target identity")
					}
				}
			}
			for _, secret := range []string{"private@example.test", "+84901234567", "PRIVATE_SUPPORT_TEXT", "PRIVATE_TOKEN", revealCase, revealCustomer, "Authorization", "Bearer"} {
				if strings.Contains(logs.String(), secret) {
					t.Fatal("support request log contains private input, target, or credential")
				}
			}
			if !strings.Contains(logs.String(), adminPrefix+"[redacted]") {
				t.Fatal("support request path was not redacted")
			}
		})
	}
}

type supportReadProbe struct {
	stubRepository
	calls int
	q     supportQuery
	err   error
}

func (p *supportReadProbe) SupportQueue(ctx context.Context, q supportQuery) (supportPage, error) {
	p.calls++
	p.q = q
	if _, ok := ctx.Deadline(); !ok {
		panic("unbounded read")
	}
	return supportPage{Availability: "available", Items: []supportQueueItem{}, Limit: q.Limit, Offset: q.Offset}, p.err
}
func (p *supportReadProbe) SupportDetail(context.Context, string) (supportCase, error) {
	p.calls++
	return supportCase{ID: revealCase, Title: "Reach private@example.test", Summary: "Call +84901234567", Version: 1, Status: "new"}, p.err
}
func (p *supportReadProbe) SupportHistory(context.Context, string, supportQuery) (supportHistory, error) {
	p.calls++
	return supportHistory{Availability: "available", Items: []supportEvent{}}, p.err
}
func (p *supportReadProbe) SupportSummary(context.Context, supportQuery) (supportSummary, error) {
	p.calls++
	return supportSummary{Availability: "available"}, p.err
}

func TestM4SupportReadRoutesPrivacyAndAudit(t *testing.T) {
	for _, tail := range []string{"", "/summary", "/" + revealCase, "/" + revealCase + "/history"} {
		for _, mode := range []string{"ok", "deny", "audit", "source", "not_found", "bad_query", "bad_id", "method"} {
			t.Run(tail+"/"+mode, func(t *testing.T) {
				cfg := testConfig()
				cfg.ContactSubjects = nil
				cfg.ContactRevealSubjects = nil
				cfg.SupportReadSubjects = map[string]bool{operatorSubject: true}
				p := &supportReadProbe{}
				path := adminPrefix + "support-cases" + tail
				method := "GET"
				want := 200
				switch mode {
				case "deny":
					cfg.SupportReadSubjects = nil
					want = 403
				case "audit":
					p.auditErr = errors.New("private")
					want = 503
				case "source":
					p.err = errors.New("private")
					want = 503
				case "not_found":
					p.err = admincommand.ErrNotFound
					want = 404
				case "bad_query":
					path += "?email=private@example.test"
					want = 400
				case "bad_id":
					path = adminPrefix + "support-cases/not-a-uuid"
					want = 400
				case "method":
					method = "POST"
					want = 404
				}
				w := request(newHandler(cfg, p, time.Now), method, path, adminToken(t, cfg))
				if w.Code != want {
					t.Fatalf("got=%d want=%d body=%s", w.Code, want, w.Body.String())
				}
				if strings.Contains(w.Body.String(), "private@example.test") || strings.Contains(w.Body.String(), "+84901234567") {
					t.Fatal("support access revealed raw contact")
				}
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("cache policy missing")
				}
				if (mode == "deny" || mode == "audit" || mode == "bad_query" || mode == "bad_id" || mode == "method") && p.calls != 0 {
					t.Fatal("unauthorized/invalid/unaudited request reached support data")
				}
				if mode == "ok" && (p.calls != 1 || len(p.audits) != 1 || p.audits[0].Outcome != "allowed") {
					t.Fatal("support read must be audited")
				}
				for _, a := range p.audits {
					if strings.Contains(a.Subject+a.Route+a.Outcome, "private") {
						t.Fatal("raw query/source in audit")
					}
				}
			})
		}
	}
}

func TestM4SupportQueryBounds(t *testing.T) {
	for _, raw := range []string{"limit=0", "limit=101", "offset=-1", "offset=10001", "status=bogus", "priority=HIGH", "limit=1&limit=2", "status=", "assignee=private@example.test", "requester_id=no", "tenant_id=no", "token=private"} {
		if _, e := parseSupportQuery(raw, "support-list"); e == nil {
			t.Errorf("accepted query %s", raw)
		}
	}
	q, e := parseSupportQuery("limit=100&offset=10000&status=pending&priority=urgent&assignee="+operatorSubject+"&requester_id="+revealCustomer+"&tenant_id="+revealCase, "support-list")
	if e != nil || q.Limit != 100 || q.Offset != 10000 || q.Status != "pending" || q.Priority != "urgent" {
		t.Fatal("valid queue filters rejected")
	}
	for route, raw := range map[string]string{"support-summary": "limit=1", "support-history": "priority=high", "support-detail": "offset=0"} {
		if _, e := parseSupportQuery(raw, route); e == nil {
			t.Errorf("unexpected filter accepted for %s", route)
		}
	}
}

func TestM4ServerDerivedScopesAndMe(t *testing.T) {
	for _, mode := range []string{"none", "read", "manage", "both"} {
		t.Run(mode, func(t *testing.T) {
			cfg := testConfig()
			cfg.ContactSubjects = nil
			cfg.ContactRevealSubjects = nil
			if mode == "read" || mode == "both" {
				cfg.SupportReadSubjects = map[string]bool{operatorSubject: true}
			}
			if mode == "manage" || mode == "both" {
				cfg.SupportManageSubjects = map[string]bool{operatorSubject: true}
			}
			token := adminToken(t, cfg)
			w := request(newHandler(cfg, &stubRepository{}, time.Now), "GET", adminPrefix+"me", token)
			if w.Code != 200 {
				t.Fatal(w.Body.String())
			}
			var me struct {
				Scopes []string `json:"scopes"`
			}
			if json.Unmarshal(w.Body.Bytes(), &me) != nil {
				t.Fatal("invalid me")
			}
			have := map[string]bool{}
			for _, s := range me.Scopes {
				have[s] = true
			}
			if have["admin.support.read"] != (mode == "read" || mode == "both") || have["admin.support.manage"] != (mode == "manage" || mode == "both") || have[scopeContactsRead] || have[scopeContactsReveal] {
				t.Fatalf("unexpected grants: %v", me.Scopes)
			}
			if cfg.routeAllowed(operatorSubject, "support-list") != have["admin.support.read"] || cfg.routeAllowed(operatorSubject, "support-command") != have["admin.support.manage"] {
				t.Fatal("route scope differs from me")
			}
		})
	}
	cfg := testConfig()
	cfg.SupportManageSubjects = map[string]bool{revealCustomer: true}
	if cfg.validate() == nil {
		t.Fatal("unallowlisted support grant accepted")
	}
	cfg = testConfig()
	cfg.Production = true
	cfg.SupportManageSubjects = map[string]bool{operatorSubject: true}
	cfg.InternalServiceSecret = ""
	if cfg.validate() == nil {
		t.Fatal("production support owner secret missing")
	}
}
func TestM4SupportOwnerBridge(t *testing.T) {
	for _, tc := range []string{"success", "audit", "unknown", "oversize", "conflict", "bad_request", "forbidden", "not_found", "unavailable", "redirect", "private_response", "trailing", "query"} {
		t.Run(tc, func(t *testing.T) {
			calls := 0
			owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/internal/v1/admin/support-cases/"+revealCase+"/commands" || r.Header.Get("X-Livento-Internal-Secret") == "" || r.Header.Get("Authorization") == "" || r.Header.Get("Idempotency-Key") != revealCustomer {
					t.Error("bridge credentials/path")
				}
				status := 200
				switch tc {
				case "conflict":
					status = 409
				case "bad_request":
					status = 400
				case "forbidden":
					status = 403
				case "not_found":
					status = 404
				case "unavailable":
					status = 500
				case "redirect":
					status = 302
					w.Header().Set("Location", "http://untrusted.invalid")
				}
				w.WriteHeader(status)
				if tc == "private_response" {
					_, _ = w.Write([]byte(`{"email":"private@example.test"}`))
					return
				}
				out := `{"id":"` + revealCase + `","version":2,"status":"open","updated_at":"2026-10-17T00:00:00Z"}`
				if tc == "trailing" {
					out += ` {}`
				}
				_, _ = w.Write([]byte(out))
			}))
			defer owner.Close()
			cfg := testConfig()
			if f := reflect.ValueOf(&cfg).Elem().FieldByName("SupportManageSubjects"); f.IsValid() {
				f.Set(reflect.ValueOf(map[string]bool{operatorSubject: true}))
			}
			cfg.CustomerBaseURL = owner.URL
			repo := &stubRepository{}
			body := `{"action":"status","status":"open","expected_version":1,"purpose":"support_request"}`
			path := adminPrefix + "support-cases/" + revealCase + "/commands"
			want := 200
			switch tc {
			case "audit":
				repo.auditErr = errors.New("private")
				want = 503
			case "unknown":
				body = strings.TrimSuffix(body, "}") + `,"email":"private@example.test"}`
				want = 400
			case "oversize":
				body = strings.Repeat("x", 5000)
				want = 400
			case "conflict":
				want = 409
			case "bad_request":
				want = 400
			case "forbidden":
				want = 403
			case "not_found":
				want = 404
			case "unavailable", "redirect", "private_response", "trailing":
				want = 503
			case "query":
				path += "?secret=private"
				want = 400
			}
			req := httptest.NewRequest("POST", path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+adminToken(t, cfg))
			req.Header.Set("Idempotency-Key", revealCustomer)
			w := httptest.NewRecorder()
			newHandler(cfg, repo, time.Now).ServeHTTP(w, req)
			if w.Code != want || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("got %d want %d: %s", w.Code, want, w.Body.String())
			}
			if (tc == "audit" || tc == "unknown" || tc == "oversize" || tc == "query") && calls != 0 {
				t.Fatal("invalid/unaudited command reached owner")
			}
			for _, a := range repo.audits {
				if strings.Contains(a.Subject+a.Route+a.Outcome, "private") {
					t.Fatal("audit leaks input")
				}
			}
		})
	}
}
