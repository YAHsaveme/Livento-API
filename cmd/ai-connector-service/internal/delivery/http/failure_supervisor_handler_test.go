package http

import (
	"encoding/json"
	nethttp "net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

type fakeHealthSource struct{ calls int }

func (f *fakeHealthSource) Health() usecase.SupervisorHealth {
	f.calls++
	return usecase.SupervisorHealth{Enabled: true, Scans: 3, Decisions: map[string]int64{"runtime_lost": 1}}
}

func supervisorRouter(src SupervisorHealthSource, secret string) nethttp.Handler {
	r := chi.NewRouter()
	r.Route("/internal/v1/failure-supervisor", NewFailureSupervisorHandler(src, secret).RegisterRoutes)
	return r
}

func TestFailureSupervisorHealthFailsClosedWhenDisabledOrUnconfigured(t *testing.T) {
	src := &fakeHealthSource{}
	for name, h := range map[string]nethttp.Handler{
		"no source": supervisorRouter(nil, "s3cret"),
		"no secret": supervisorRouter(src, ""),
		"both":      supervisorRouter(nil, ""),
	} {
		rec := call(h, nethttp.MethodGet, "/internal/v1/failure-supervisor/health", "s3cret", nil)
		if rec.Code != nethttp.StatusServiceUnavailable {
			t.Fatalf("%s: status = %d, want 503 even for an authenticated call", name, rec.Code)
		}
	}
	if src.calls != 0 {
		t.Fatal("a disabled handler must not read the source")
	}
}

func TestFailureSupervisorHealthRequiresTheSecret(t *testing.T) {
	src := &fakeHealthSource{}
	h := supervisorRouter(src, "s3cret")
	for _, secret := range []string{"", "wrong", "s3cre", "s3cret2"} {
		if rec := call(h, nethttp.MethodGet, "/internal/v1/failure-supervisor/health", secret, nil); rec.Code != nethttp.StatusUnauthorized {
			t.Fatalf("secret %q: status = %d, want 401", secret, rec.Code)
		}
	}
	if src.calls != 0 {
		t.Fatal("an unauthenticated call must not read the source")
	}
	rec := call(h, nethttp.MethodGet, "/internal/v1/failure-supervisor/health", "s3cret", nil)
	if rec.Code != nethttp.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status = %d cache = %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	var body struct {
		Data usecase.SupervisorHealth `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.Scans != 3 || body.Data.Decisions["runtime_lost"] != 1 {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatal("the response must not echo the secret")
	}
	if rec := call(h, nethttp.MethodPost, "/internal/v1/failure-supervisor/health", "s3cret", nil); rec.Code == nethttp.StatusOK {
		t.Fatal("the health route is read-only")
	}
}
