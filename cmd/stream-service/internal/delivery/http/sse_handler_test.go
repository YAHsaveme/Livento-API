package httpdelivery

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

func TestSSEHandlerRequiresJWT(t *testing.T) {
	router := newTestSSERouter(config.JWTConfig{Secret: "secret"})
	req := httptest.NewRequest(http.MethodGet, "/workspaces/tenant-1/streams/sess-1/events/", nil)
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestSSEHandlerRejectsTenantClaimMismatch(t *testing.T) {
	cfg := config.JWTConfig{Secret: "secret"}
	router := newTestSSERouter(cfg)
	req := httptest.NewRequest(http.MethodGet, "/workspaces/tenant-1/streams/sess-1/events/", nil)
	req.Header.Set("Authorization", "Bearer "+signStreamSSEToken(t, cfg, middleware.Claims{
		UserID:   "user-1",
		TenantID: "tenant-2", TenantIDs: []string{"tenant-2"}, TenantRoles: map[string]string{"tenant-2": "owner"},
	}))
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d body=%s", rec.Code, http.StatusForbidden, rec.Body.String())
	}
}

func TestSSEHandlerStreamsOnlyTenantSessionEvents(t *testing.T) {
	cfg := config.JWTConfig{Secret: "secret"}
	broker := NewSSEBroker(nil)
	handler := NewSSEHandler(broker, cfg, nil)
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/streams/{sessionID}/events", handler.RegisterRoutes)

	server := httptest.NewServer(router)
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/workspaces/tenant-1/streams/sess-1/events/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+signStreamSSEToken(t, cfg, middleware.Claims{
		UserID:   "user-1",
		TenantID: "tenant-1", TenantIDs: []string{"tenant-1"}, TenantRoles: map[string]string{"tenant-1": "owner"},
	}))

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("GET SSE stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	reader := bufio.NewReader(resp.Body)
	readStreamUntilContains(t, reader, "connected")
	broker.Publish("tenant-2", "sess-1", "chat.message", map[string]string{"text": "wrong tenant"})
	broker.Publish("tenant-1", "sess-1", "chat.message", map[string]string{"text": "right tenant"})
	body := readStreamUntilContains(t, reader, "right tenant")

	if strings.Contains(body, "wrong tenant") {
		t.Fatalf("SSE leaked cross-tenant event: %s", body)
	}
}

func TestSSEHandlerReplaysAfterLastEventID(t *testing.T) {
	cfg := config.JWTConfig{Secret: "secret"}
	broker := NewSSEBroker(nil)
	handler := NewSSEHandler(broker, cfg, nil)
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/streams/{sessionID}/events", handler.RegisterRoutes)

	acknowledgedID := broker.Publish("tenant-1", "sess-1", "chat.message", map[string]string{"text": "already received"})
	nextID := broker.Publish("tenant-1", "sess-1", "chat.message", map[string]string{"text": "missed while offline"})

	server := httptest.NewServer(router)
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/workspaces/tenant-1/streams/sess-1/events/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+signStreamSSEToken(t, cfg, middleware.Claims{
		UserID:   "user-1",
		TenantID: "tenant-1", TenantIDs: []string{"tenant-1"}, TenantRoles: map[string]string{"tenant-1": "owner"},
	}))
	req.Header.Set("Last-Event-ID", acknowledgedID)

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("GET SSE stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("X-Livento-Replay-Count"); got != "1" {
		t.Fatalf("X-Livento-Replay-Count = %q, want 1", got)
	}

	reader := bufio.NewReader(resp.Body)
	readStreamUntilContains(t, reader, "connected")
	body := readStreamUntilContains(t, reader, "missed while offline")
	if !strings.Contains(body, "id: "+nextID) {
		t.Fatalf("replay missing next event id: %s", body)
	}
	if strings.Contains(body, "already received") {
		t.Fatalf("replay included acknowledged event: %s", body)
	}
}

func TestSSEHandlerReportsReplayGap(t *testing.T) {
	cfg := config.JWTConfig{Secret: "secret"}
	broker := NewSSEBroker(nil)
	broker.replayLimit = 2
	handler := NewSSEHandler(broker, cfg, nil)
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/streams/{sessionID}/events", handler.RegisterRoutes)

	expiredID := broker.Publish("tenant-1", "sess-1", "chat.message", map[string]string{"text": "expired"})
	broker.Publish("tenant-1", "sess-1", "chat.message", map[string]string{"text": "available 1"})
	broker.Publish("tenant-1", "sess-1", "chat.message", map[string]string{"text": "available 2"})

	server := httptest.NewServer(router)
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/workspaces/tenant-1/streams/sess-1/events/?lastEventId="+expiredID, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+signStreamSSEToken(t, cfg, middleware.Claims{
		UserID:   "user-1",
		TenantID: "tenant-1", TenantIDs: []string{"tenant-1"}, TenantRoles: map[string]string{"tenant-1": "owner"},
	}))

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("GET SSE stream: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("X-Livento-Replay-Gap"); got != "true" {
		t.Fatalf("X-Livento-Replay-Gap = %q, want true", got)
	}

	reader := bufio.NewReader(resp.Body)
	readStreamUntilContains(t, reader, "connected")
	readStreamUntilContains(t, reader, "event: replay.gap")
	gap := readStreamUntilContains(t, reader, `"last_event_id":"`+expiredID+`"`)
	if !strings.Contains(gap, `"last_event_id":"`+expiredID+`"`) {
		t.Fatalf("gap payload missing expired id: %s", gap)
	}
}

func newTestSSERouter(jwtCfg config.JWTConfig) chi.Router {
	broker := NewSSEBroker(nil)
	handler := NewSSEHandler(broker, jwtCfg, nil)
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/streams/{sessionID}/events", handler.RegisterRoutes)
	return router
}

func signStreamSSEToken(t *testing.T, cfg config.JWTConfig, claims middleware.Claims) string {
	t.Helper()
	claims.RegisteredClaims = jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &claims)
	tokenString, err := token.SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return tokenString
}

type streamLineRead struct {
	line string
	err  error
}

func readStreamUntilContains(t *testing.T, reader *bufio.Reader, needle string) string {
	t.Helper()
	deadline := time.After(time.Second)
	var body strings.Builder
	for {
		lineRead := make(chan streamLineRead, 1)
		go func() {
			line, err := reader.ReadString('\n')
			lineRead <- streamLineRead{line: line, err: err}
		}()

		select {
		case <-deadline:
			t.Fatalf("timed out waiting for %q in body: %s", needle, body.String())
		case result := <-lineRead:
			if result.err != nil {
				t.Fatalf("read SSE stream: %v; body=%s", result.err, body.String())
			}
			body.WriteString(result.line)
			if strings.Contains(body.String(), needle) {
				return body.String()
			}
		}
	}
}
