package runtimeops

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEveryReviewedOperationUsesItsMethodRouteAndCredential(t *testing.T) {
	catalog, err := loadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Operations) != 35 {
		t.Fatal("AI contract changed; review all capability mappings before updating this expected count")
	}
	for _, op := range catalog.Operations {
		if strings.Contains(op.Path, "/execution") {
			t.Fatal("execution control escaped the tenant-scoped facade")
		}
		if sessionScopedMutation(op.Path, op.Method) {
			t.Fatalf("session-scoped mutation %s %s escaped the tenant-scoped facade", op.Method, op.Path)
		}
	}
	for _, op := range catalog.Operations {
		t.Run(op.ID, func(t *testing.T) {
			parameters, query := map[string]string{}, map[string]string{}
			for _, parameter := range op.Parameters {
				if parameter.In == "path" {
					parameters[parameter.Name] = "resource-01"
				}
				if parameter.In == "query" {
					query[parameter.Name] = "product"
				}
			}
			expectedPath, err := operationPath(op, parameters, query)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != op.Method || r.URL.RequestURI() != expectedPath {
					t.Errorf("unexpected upstream route %s %s", r.Method, r.URL.RequestURI())
				}
				token := "viewer-test"
				if strings.Contains(op.Path, "/admin/") || strings.Contains(op.Path, "/engines") {
					token = "admin-test"
				}
				if r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("incorrect server credential")
				}
				if r.Header.Get("Idempotency-Key") != "test-operation" {
					t.Error("request identity lost")
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"ok":true}`))
			}))
			defer upstream.Close()
			h := New(Options{Origin: upstream.URL, ViewerToken: "viewer-test", AdminToken: "admin-test", UserIDs: []string{"operator"}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
			body, _ := json.Marshal(execution{OperationID: op.ID, Parameters: parameters, Query: query, Body: json.RawMessage(`{}`), IdempotencyKey: "test-operation"})
			w := httptest.NewRecorder()
			routerFor(h, "operator").ServeHTTP(w, httptest.NewRequest("POST", "/execute", bytes.NewReader(body)))
			if w.Code != 200 || calls != 1 {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, calls, w.Body)
			}
		})
	}
}

func TestBinaryAndProgressAreNotWrappedAsJSON(t *testing.T) {
	for _, scenario := range []struct{ name, contentType, body string }{
		{"audio", "audio/wav", "RIFF\x00\x01\xffWAVE"},
		{"progress", "text/event-stream", "event: completed\ndata: {\"version\":1}\n\n"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", scenario.contentType)
				w.Write([]byte(scenario.body))
			}))
			defer upstream.Close()
			h := New(Options{Origin: upstream.URL, ViewerToken: "server", UserIDs: []string{"operator"}})
			id := operationID(t, h, "/api/v1/avatars", "GET")
			w := httptest.NewRecorder()
			routerFor(h, "operator").ServeHTTP(w, httptest.NewRequest("POST", "/execute", strings.NewReader(`{"operation_id":"`+id+`"}`)))
			if w.Code != 200 || w.Body.String() != scenario.body || w.Header().Get("Content-Type") != scenario.contentType {
				t.Fatal("upstream body or media type altered")
			}
			if w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatal("sensitive response may be cached")
			}
			if scenario.name == "progress" && !w.Flushed {
				t.Fatal("progress buffered")
			}
		})
	}
}

func TestMissingAdminCredentialAndOversizedInputNeverReachAI(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer upstream.Close()
	h := New(Options{Origin: upstream.URL, ViewerToken: "server", UserIDs: []string{"operator"}})
	id := operationID(t, h, "/api/v1/admin/config", "GET")
	for _, scenario := range []struct {
		body   string
		status int
	}{
		{`{"operation_id":"` + id + `"}`, 503},
		{`{"operation_id":"` + id + `","body":{"text":"` + strings.Repeat("a", 2<<20) + `"}}`, 400},
	} {
		w := httptest.NewRecorder()
		routerFor(h, "operator").ServeHTTP(w, httptest.NewRequest("POST", "/execute", strings.NewReader(scenario.body)))
		if w.Code != scenario.status {
			t.Fatalf("status=%d", w.Code)
		}
	}
	if calls != 0 {
		t.Fatal("rejected request reached AI")
	}
}

func TestUnsupportedUpstreamResponseFailsClearly(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<html>proxy error</html>"))
	}))
	defer upstream.Close()
	h := New(Options{Origin: upstream.URL, ViewerToken: "server", UserIDs: []string{"operator"}})
	id := operationID(t, h, "/api/v1/avatars", "GET")
	w := httptest.NewRecorder()
	routerFor(h, "operator").ServeHTTP(w, httptest.NewRequest("POST", "/execute", strings.NewReader(`{"operation_id":"`+id+`"}`)))
	if w.Code != 502 || !strings.Contains(w.Body.String(), "AI_INVALID_RESPONSE") {
		t.Fatal("HTML mislabeled as JSON")
	}
}
