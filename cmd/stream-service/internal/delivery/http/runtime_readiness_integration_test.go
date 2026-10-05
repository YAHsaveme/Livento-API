package httpdelivery_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	httpdelivery "github.com/livento/livento/cmd/stream-service/internal/delivery/http"
	"github.com/livento/livento/cmd/stream-service/internal/repository"
	"github.com/livento/livento/cmd/stream-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

// FIND-1 PostgreSQL HTTP integration: the real stream-service router, auth,
// usecase and repository, plus the internal runtime callback route, against a
// disposable database migrated to 000041. The ai-connector-owned
// ai_runtime_sessions row is written directly, exactly as ai-connector stores
// it. Only baseline-available constructors are used, so this suite is also the
// negative control against the accepted main.
type readinessEnv struct {
	t        *testing.T
	db       *pgxpool.Pool
	server   *httptest.Server
	jwt      string
	internal string
	tenant   string
	host     string
	config   string
	owner    string
}

func newReadinessEnv(t *testing.T) *readinessEnv {
	t.Helper()
	return newReadinessEnvWith(t, usecase.Options{})
}

func newReadinessEnvWith(t *testing.T, opts usecase.Options) *readinessEnv {
	t.Helper()
	raw := os.Getenv("LIVENTO_FIND1_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_FIND1_TEST_DATABASE_URL for isolated PostgreSQL FIND-1 integration tests")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_find1_test" {
		t.Fatal("FIND-1 integration tests require a loopback livento_find1_test database")
	}
	db, err := pgxpool.New(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	e := &readinessEnv{
		t: t, db: db, jwt: uuid.NewString(), internal: uuid.NewString(),
		tenant: uuid.NewString(), host: uuid.NewString(), config: uuid.NewString(), owner: uuid.NewString(),
	}
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, e.owner, e.owner+"@find1.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, e.tenant, "t-"+e.tenant, e.owner)
	e.exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host')`, e.host, e.tenant)
	e.exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, e.config, e.host, e.tenant)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	streams := usecase.NewStreamUsecase(repository.NewPostgresStreamRepository(db), usecase.NewLoggingPublisher(logger), nil, opts)
	router := chi.NewRouter()
	router.Use(middleware.RequestID)
	httpdelivery.NewStreamHandler(streams, config.JWTConfig{Secret: e.jwt}).RegisterRoutes(router)
	router.Route("/internal/ai", httpdelivery.NewInternalAIRuntimeHandler(streams, e.internal, logger).RegisterRoutes)
	e.server = httptest.NewServer(router)
	t.Cleanup(e.server.Close)
	return e
}

func (e *readinessEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.t.Context(), sql, args...); err != nil {
		e.t.Fatalf("fixture %q: %v", sql, err)
	}
}

type readinessResult struct {
	status int
	code   string
	state  string
}

func (e *readinessEnv) do(path string, internal bool, body any) readinessResult {
	e.t.Helper()
	encoded, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(e.t.Context(), http.MethodPost, e.server.URL+path, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	if internal {
		req.Header.Set("X-Livento-Internal-Secret", e.internal)
	} else {
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, middleware.Claims{
			RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
			TokenType:        "access", UserID: e.owner, TenantIDs: []string{e.tenant}, TenantRoles: map[string]string{e.tenant: "owner"},
		}).SignedString([]byte(e.jwt))
		if err != nil {
			e.t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var envelope struct {
		Data  struct{ ID, Status string } `json:"data"`
		Error *struct{ Code string }      `json:"error"`
	}
	_ = json.Unmarshal(raw, &envelope)
	result := readinessResult{status: resp.StatusCode, state: envelope.Data.Status}
	if envelope.Error != nil {
		result.code = envelope.Error.Code
	}
	if resp.StatusCode >= 500 {
		e.t.Fatalf("POST %s = %d: %s", path, resp.StatusCode, raw)
	}
	return result
}

func (e *readinessEnv) streamPath(id, action string) string {
	return "/workspaces/" + e.tenant + "/streams/" + id + "/" + action
}

// preparingSession creates a session through the API (so the server applies
// its own classification default) and starts it.
func (e *readinessEnv) preparingSession() string {
	e.t.Helper()
	encoded, _ := json.Marshal(map[string]any{
		"ai_host_id": e.host, "ai_host_config_id": e.config, "title": "FIND-1", "platform_account_id": "account-1",
		"scheduled_start_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
		"scheduled_end_at":   time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
		"metadata":           map[string]any{"p0_execution_contract": "p0.execution.v1", "execution_generation": "forged"},
	})
	req, _ := http.NewRequestWithContext(e.t.Context(), http.MethodPost, e.server.URL+"/workspaces/"+e.tenant+"/streams/", bytes.NewReader(encoded))
	token, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, middleware.Claims{
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		TokenType:        "access", UserID: e.owner, TenantIDs: []string{e.tenant}, TenantRoles: map[string]string{e.tenant: "owner"},
	}).SignedString([]byte(e.jwt))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var created struct {
		Data struct{ ID string } `json:"data"`
	}
	raw, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(raw, &created); err != nil || created.Data.ID == "" {
		e.t.Fatalf("create session %d: %s", resp.StatusCode, raw)
	}
	if got := e.do(e.streamPath(created.Data.ID, "start"), false, map[string]any{}); got.state != "preparing" {
		e.t.Fatalf("start = %+v", got)
	}
	return created.Data.ID
}

// runtimeRow stores the ai-connector-owned runtime row for the session and
// returns its generation (the row ID).
func (e *readinessEnv) runtimeRow(sessionID, status string, bound bool) string {
	e.t.Helper()
	generation := uuid.NewString()
	runtimeSessionID := "rt-" + generation
	metadata := map[string]any{"execution_contract": "p0.execution.v1", "execution_generation": generation}
	if bound {
		metadata["merchant_binding"] = map[string]any{"generation": generation, "runtime_session_id": runtimeSessionID, "script_set_id": "set-1"}
	}
	encoded, _ := json.Marshal(metadata)
	e.exec(`INSERT INTO ai_runtime_sessions (id, tenant_id, stream_session_id, ai_host_id, ai_host_config_id, runtime_session_id, idempotency_key, request_hash, status, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, repeat('a', 64), $8, $9::jsonb)`,
		generation, e.tenant, sessionID, e.host, e.config, runtimeSessionID, "key-"+generation, status, encoded)
	return generation
}

func (e *readinessEnv) readyCallback(sessionID, generation string) readinessResult {
	return e.do("/internal/ai/runtime-ready", true, map[string]any{
		"tenant_id": e.tenant, "stream_session_id": sessionID, "ai_session_id": "rt-" + generation, "generation": generation,
	})
}

func TestFIND1OwnerAdminCannotForceP0ReadyOrLiveWithoutEvidence(t *testing.T) {
	e := newReadinessEnv(t)
	session := e.preparingSession()
	e.runtimeRow(session, "active", false)
	if got := e.do(e.streamPath(session, "ready"), false, map[string]any{"metadata": map[string]any{"execution_generation": "forged"}}); got.status != http.StatusConflict {
		t.Fatalf("Owner /ready on unbound P0 session = %+v, want 409", got)
	}
	if got := e.do(e.streamPath(session, "go-live"), false, map[string]any{}); got.status != http.StatusConflict {
		t.Fatalf("Owner preparing -> live on P0 session = %+v, want 409", got)
	}
}

func TestFIND1RuntimeReadyRequiresRecordedBindingForCurrentGeneration(t *testing.T) {
	e := newReadinessEnv(t)
	session := e.preparingSession()
	generation := e.runtimeRow(session, "active", false)
	if got := e.readyCallback(session, uuid.NewString()); got.status != http.StatusConflict {
		t.Fatalf("stale generation callback = %+v", got)
	}
	if got := e.readyCallback(session, generation); got.status != http.StatusConflict {
		t.Fatalf("unbound current generation callback = %+v", got)
	}
	e.exec(`UPDATE ai_runtime_sessions SET metadata = metadata || jsonb_build_object('merchant_binding', jsonb_build_object('generation', id::text, 'runtime_session_id', runtime_session_id)) WHERE id = $1`, generation)
	if got := e.readyCallback(session, generation); got.status != http.StatusOK || got.state != "ready" {
		t.Fatalf("bound current generation callback = %+v", got)
	}
	if got := e.readyCallback(session, generation); got.status != http.StatusOK || got.state != "ready" {
		t.Fatalf("duplicate callback = %+v", got)
	}
	if got := e.do("/internal/ai/runtime-failed", true, map[string]any{"tenant_id": e.tenant, "stream_session_id": session, "generation": uuid.NewString(), "reason": "late"}); got.status != http.StatusConflict {
		t.Fatalf("stale failure callback = %+v", got)
	}
	if got := e.do(e.streamPath(session, "go-live"), false, map[string]any{}); got.status != http.StatusOK || got.state != "live" {
		t.Fatalf("READY -> live with evidence = %+v", got)
	}
}

func TestFIND1LegacySessionReadinessUnchanged(t *testing.T) {
	e := newReadinessEnv(t)
	session := e.preparingSession()
	e.exec(`UPDATE stream_sessions SET catalog_preparation_mode = 'legacy' WHERE id = $1`, session)
	if got := e.do(e.streamPath(session, "ready"), false, map[string]any{}); got.status != http.StatusOK || got.state != "ready" {
		t.Fatalf("legacy Owner /ready = %+v", got)
	}
}
