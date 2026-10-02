package runtimeops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/pkg/middleware"
)

func routerFor(h *Handler, user string) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), middleware.UserIDKey, user)
			// An owner in a workspace must still fail the platform operator boundary.
			ctx = context.WithValue(ctx, middleware.TenantRoleKey, "owner")
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	h.RegisterRoutes(r)
	return r
}

func operationID(t *testing.T, h *Handler, path, method string) string {
	t.Helper()
	for _, op := range h.catalog.Operations {
		if op.Path == path && op.Method == method {
			return op.ID
		}
	}
	t.Fatalf("missing reviewed operation %s %s", method, path)
	return ""
}

func TestOperatorAccessFailsClosed(t *testing.T) {
	for _, scenario := range []struct {
		name, user string
		ids        []string
		expected   int
	}{
		{"disabled", "operator", nil, 503}, {"workspace owner", "tenant-owner", []string{"operator"}, 403},
		{"unauthenticated", "", []string{"operator"}, 403}, {"named operator", "operator", []string{"operator"}, 200},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			h := New(Options{Origin: "https://ai.example.com", ViewerToken: "server-viewer", UserIDs: scenario.ids})
			w := httptest.NewRecorder()
			routerFor(h, scenario.user).ServeHTTP(w, httptest.NewRequest("GET", "/capabilities", nil))
			if w.Code != scenario.expected {
				t.Fatalf("status = %d", w.Code)
			}
			if strings.Contains(w.Body.String(), "server-viewer") {
				t.Fatal("credential exposed")
			}
		})
	}
}

func TestPathParametersCannotEscapeTheReviewedRoute(t *testing.T) {
	op := Operation{Path: "/api/v1/entities/{entity_id}", Parameters: []Parameter{{In: "path", Name: "entity_id", Required: true}}}
	for _, value := range []string{"../admin/config", "%2fadmin", "https://evil.example", "a?b=1", "a\\b", "", ".."} {
		if _, err := operationPath(op, map[string]string{"entity_id": value}, nil); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
	if got, err := operationPath(op, map[string]string{"entity_id": "entity-01"}, nil); err != nil || got != "/api/v1/entities/entity-01" {
		t.Fatalf("valid resource: %s %v", got, err)
	}
}

func TestApprovalUsesAuthenticatedActorAndServerCredential(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer server-viewer" {
			t.Error("wrong upstream identity")
		}
		if r.Header.Get("Cookie") != "" {
			t.Error("browser cookie forwarded")
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["actor"] != "operator" {
			t.Error("browser supplied actor was trusted")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "upstream-secret=value")
		w.Write([]byte(`{"status":"approved"}`))
	}))
	defer upstream.Close()
	h := New(Options{Origin: upstream.URL, ViewerToken: "server-viewer", UserIDs: []string{"operator"}})
	id := operationID(t, h, "/api/v1/script-sets/{set_id}/products/{product_id}/approve", "POST")
	body, _ := json.Marshal(execution{OperationID: id, Parameters: map[string]string{"set_id": "set-1", "product_id": "product-1"}, Body: json.RawMessage(`{"actor":"forged","version_id":"version-1"}`)})
	req := httptest.NewRequest("POST", "/execute", strings.NewReader(string(body)))
	req.Header.Set("Cookie", "private=browser")
	w := httptest.NewRecorder()
	routerFor(h, "operator").ServeHTTP(w, req)
	if w.Code != 200 || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("unexpected response %d", w.Code)
	}
}

func TestRedirectDoesNotLeakCredentials(t *testing.T) {
	requests := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests++; w.WriteHeader(200) }))
	defer target.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer upstream.Close()
	h := New(Options{Origin: upstream.URL, ViewerToken: "secret", UserIDs: []string{"operator"}})
	id := operationID(t, h, "/api/v1/avatars", "GET")
	w := httptest.NewRecorder()
	routerFor(h, "operator").ServeHTTP(w, httptest.NewRequest("POST", "/execute", strings.NewReader(`{"operation_id":"`+id+`"}`)))
	if w.Code != 502 || requests != 0 {
		t.Fatal("redirect followed")
	}
}

func TestProductionRequiresHTTPSAndRejectsUnknownInput(t *testing.T) {
	h := New(Options{Origin: "http://ai.example.com", Production: true, ViewerToken: "secret", UserIDs: []string{"operator"}})
	if h.enabled {
		t.Fatal("insecure production origin accepted")
	}
	h = New(Options{Origin: "https://ai.example.com", ViewerToken: "secret", UserIDs: []string{"operator"}})
	for _, body := range []string{`{"operation_id":"unknown"}`, `{"url":"https://evil.example"}`, `{} {}`} {
		w := httptest.NewRecorder()
		routerFor(h, "operator").ServeHTTP(w, httptest.NewRequest("POST", "/execute", strings.NewReader(body)))
		if w.Code != 400 {
			t.Errorf("status %d for %s", w.Code, body)
		}
	}
}

// P0-FB-015 C1: a platform operator must not be able to inject viewer events,
// free speech or any other session mutation into a runtime session by ID.
func TestSessionScopedMutationsAreNotInTheOperatorCatalog(t *testing.T) {
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { upstreamCalls++; w.WriteHeader(200) }))
	defer upstream.Close()
	h := New(Options{Origin: upstream.URL, ViewerToken: "server-viewer", UserIDs: []string{"operator"}})
	var document struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(backendContract, &document); err != nil {
		t.Fatal(err)
	}
	blocked := 0
	for path, methods := range document.Paths {
		for method, def := range methods {
			session := strings.HasPrefix(path, "/api/v1/sessions/{") || strings.HasPrefix(path, "/api/v1/media/livekit/room/{")
			if !session || strings.EqualFold(method, "get") {
				continue
			}
			blocked++
			if _, ok := h.operations[def.OperationID]; ok {
				t.Errorf("%s %s is exposed through the operator proxy", method, path)
			}
			body := `{"operation_id":"` + def.OperationID + `","parameters":{"session_id":"runtime-1"},"body":{"text":"hi"}}`
			w := httptest.NewRecorder()
			routerFor(h, "operator").ServeHTTP(w, httptest.NewRequest("POST", "/execute", strings.NewReader(body)))
			if w.Code != 400 || !strings.Contains(w.Body.String(), "UNKNOWN_OPERATION") {
				t.Errorf("%s %s: status %d %s", method, path, w.Code, w.Body.String())
			}
		}
	}
	if blocked < 9 {
		t.Fatalf("expected at least 9 session-scoped mutations in the contract, found %d", blocked)
	}
	if upstreamCalls != 0 {
		t.Fatalf("upstream was called %d times", upstreamCalls)
	}
	// Authoring operations stay available (C3).
	operationID(t, h, "/api/v1/script-sets", "POST")
	// C2: the TTS preview stays an isolated admin preview.
	operationID(t, h, "/api/v1/engines/tts/preview", "POST")
}
