package http

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/avatarcred"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
)

const (
	byokTenantA = "11111111-1111-4111-8111-111111111111"
	byokTenantB = "22222222-2222-4222-8222-222222222222"
	byokSecret  = "key_live_TOPSECRET_0123456789"
)

// byokRepo implements only what the routes under test call; everything else would panic (nil interface) and fail the test.
type byokRepo struct {
	domain.AvatarConnectionRepository
	mu   sync.Mutex
	rows map[string]*domain.AvatarConnectionSecret
	gone map[string]bool
}

func newByokRepo() *byokRepo {
	return &byokRepo{rows: map[string]*domain.AvatarConnectionSecret{}, gone: map[string]bool{}}
}

func (r *byokRepo) ListAvatarConnections(_ context.Context, tenantID string) ([]*domain.AvatarConnection, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []*domain.AvatarConnection{}
	for id, row := range r.rows {
		if row.TenantID == tenantID && !r.gone[id] {
			c := row.AvatarConnection
			out = append(out, &c)
		}
	}
	return out, nil
}

func (r *byokRepo) CreateAvatarConnection(_ context.Context, tenantID, _ string, conn *domain.AvatarConnection, ct []byte, keyID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	conn.Status, conn.CreatedAt = "unverified", time.Now().UTC()
	r.rows[conn.ID] = &domain.AvatarConnectionSecret{AvatarConnection: *conn, TenantID: tenantID, Ciphertext: ct, KeyID: keyID}
	return nil
}

func (r *byokRepo) GetAvatarConnectionSecret(_ context.Context, tenantID, id string) (*domain.AvatarConnectionSecret, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := r.rows[id]
	if row == nil || row.TenantID != tenantID || r.gone[id] {
		return nil, domain.ErrAvatarConnectionNotFound
	}
	c := *row
	return &c, nil
}

func (r *byokRepo) RecordAvatarConnectionCheck(context.Context, string, string, string, string, string) (time.Time, error) {
	return time.Now().UTC(), nil
}

func (r *byokRepo) DeleteAvatarConnection(_ context.Context, tenantID, _, id string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := r.rows[id]
	if row == nil || row.TenantID != tenantID || r.gone[id] {
		return 0, domain.ErrAvatarConnectionNotFound
	}
	r.gone[id] = true
	return 2, nil
}

type byokChecker struct {
	err  error
	code string
}

func (c byokChecker) CheckAvatarCredential(context.Context, usecase.AvatarCredentialCheckRequest) (string, error) {
	return c.code, c.err
}

func byokService(t *testing.T, repo domain.AvatarConnectionRepository, checker usecase.AvatarCredentialChecker) *usecase.AvatarConnectionService {
	t.Helper()
	vault, transit, err := avatarcred.LoadKeys(func(name string) string {
		switch name {
		case "AVATAR_CRED_MASTER_KEY":
			return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
		case "AVATAR_CRED_TRANSIT_KEY":
			return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return usecase.NewAvatarConnectionService(repo, usecase.AvatarConnectionOptions{
		Providers: map[string]bool{"lemonslice": true, "simli": true}, Vault: vault, Transit: transit, Checker: checker,
		Plans: paidTenant{},
	})
}

type paidTenant struct{}

func (paidTenant) TenantHasPaidPlan(context.Context, string) (bool, error) { return true, nil }

// serveByok mounts the real routes behind the real WorkspaceContext; the JWT grants roles per tenant.
func serveByok(svc *usecase.AvatarConnectionService, roles map[string]string, method, tenant, path, body string) *httptest.ResponseRecorder {
	handler := NewAIRuntimeHandler(&rescueHandlerControl{}, nil)
	if svc != nil {
		handler.SetAvatarConnections(svc)
	}
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/ai-runtime", func(r chi.Router) {
		r.Use(middleware.WorkspaceContext)
		handler.RegisterRoutes(r)
	})
	tenants := make([]string, 0, len(roles))
	for id := range roles {
		tenants = append(tenants, id)
	}
	ctx := context.WithValue(context.Background(), middleware.UserIDKey, "user-1")
	ctx = context.WithValue(ctx, middleware.TenantIDsKey, tenants)
	ctx = context.WithValue(ctx, middleware.TenantRolesKey, roles)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/workspaces/"+tenant+"/ai-runtime"+path, strings.NewReader(body)).WithContext(ctx)
	router.ServeHTTP(rec, req)
	return rec
}

type byokEnvelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var env byokEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error == nil {
		t.Fatalf("not an error envelope (%d): %s", rec.Code, rec.Body.String())
	}
	return env.Error.Code
}

const createBody = `{"provider":"simli","label":"Simli shop","api_key":"` + byokSecret + `","accept_terms":true}`

func TestBYOKRoutesDisabledByDefault(t *testing.T) {
	roles := map[string]string{byokTenantA: "owner"}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/avatar-connections"}, {http.MethodPost, "/avatar-connections"},
		{http.MethodPost, "/avatar-connections/" + byokTenantA + "/check"}, {http.MethodDelete, "/avatar-connections/" + byokTenantA},
		{http.MethodGet, "/byok-avatars"}, {http.MethodPost, "/byok-avatars"},
		{http.MethodPatch, "/byok-avatars/" + byokTenantA}, {http.MethodDelete, "/byok-avatars/" + byokTenantA},
	} {
		rec := serveByok(nil, roles, tc.method, byokTenantA, tc.path, createBody)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "BYOK_AVATAR_DISABLED" || rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestBYOKRolesAndTenantMembership(t *testing.T) {
	repo := newByokRepo()
	svc := byokService(t, repo, byokChecker{code: "ok"})
	for role, want := range map[string]int{"owner": 201, "admin": 201, "operator": 403, "member": 403, "": 403} {
		rec := serveByok(svc, map[string]string{byokTenantA: role}, http.MethodPost, byokTenantA, "/avatar-connections", createBody)
		if rec.Code != want {
			t.Fatalf("POST as %q: %d %s", role, rec.Code, rec.Body.String())
		}
		if want == 403 && role != "" && errCode(t, rec) != "FORBIDDEN" {
			t.Fatalf("role %q code: %s", role, rec.Body.String())
		}
	}
	for role, want := range map[string]int{"owner": 200, "admin": 200, "operator": 200, "member": 403} {
		if rec := serveByok(svc, map[string]string{byokTenantA: role}, http.MethodGet, byokTenantA, "/avatar-connections", ""); rec.Code != want {
			t.Fatalf("GET as %q: %d", role, rec.Code)
		}
	}
	// Operator can neither check nor delete.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/avatar-connections/" + byokTenantA + "/check"}, {http.MethodDelete, "/avatar-connections/" + byokTenantA},
		{http.MethodPost, "/byok-avatars"}, {http.MethodDelete, "/byok-avatars/" + byokTenantA},
	} {
		if rec := serveByok(svc, map[string]string{byokTenantA: "operator"}, tc.method, byokTenantA, tc.path, "{}"); rec.Code != 403 {
			t.Fatalf("operator %s %s: %d", tc.method, tc.path, rec.Code)
		}
	}
	// A member of workspace A has no access to workspace B at all (middleware), reads or writes.
	only := map[string]string{byokTenantA: "owner"}
	for _, tc := range []struct{ method, body string }{{http.MethodGet, ""}, {http.MethodPost, createBody}} {
		if rec := serveByok(svc, only, tc.method, byokTenantB, "/avatar-connections", tc.body); rec.Code != http.StatusForbidden {
			t.Fatalf("cross-tenant %s: %d %s", tc.method, rec.Code, rec.Body.String())
		}
	}
	if len(repo.rows) != 2 {
		t.Fatalf("only the two permitted creates may have stored rows, got %d", len(repo.rows))
	}
}

func TestBYOKCrossTenantConnectionIdIsNotFound(t *testing.T) {
	repo := newByokRepo()
	svc := byokService(t, repo, byokChecker{code: "ok"})
	rec := serveByok(svc, map[string]string{byokTenantB: "owner"}, http.MethodPost, byokTenantB, "/avatar-connections", createBody)
	var env byokEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	var created struct{ ID string }
	_ = json.Unmarshal(env.Data, &created)
	if rec.Code != 201 || created.ID == "" {
		t.Fatal(rec.Body.String())
	}
	both := map[string]string{byokTenantA: "owner", byokTenantB: "owner"}
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/avatar-connections/" + created.ID + "/check"}, {http.MethodDelete, "/avatar-connections/" + created.ID},
	} {
		rec := serveByok(svc, both, tc.method, byokTenantA, tc.path, "")
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "AVATAR_CONNECTION_NOT_FOUND" {
			t.Fatalf("%s: %d %s", tc.method, rec.Code, rec.Body.String())
		}
	}
	// Tenant A's own list shows nothing of tenant B.
	rec = serveByok(svc, both, http.MethodGet, byokTenantA, "/avatar-connections", "")
	if strings.Contains(rec.Body.String(), created.ID) {
		t.Fatalf("tenant A sees tenant B's connection: %s", rec.Body.String())
	}
}

// captureLogs routes the default logger into a buffer for the test.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestBYOKNoSecretInAnyResponseOrLog(t *testing.T) {
	logs := captureLogs(t)
	repo := newByokRepo()
	svc := byokService(t, repo, byokChecker{code: "ok"})
	roles := map[string]string{byokTenantA: "owner"}
	var all strings.Builder
	rec := serveByok(svc, roles, http.MethodPost, byokTenantA, "/avatar-connections", createBody)
	all.WriteString(rec.Body.String())
	var env byokEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	var created struct {
		ID         string `json:"id"`
		SecretHint string `json:"secret_hint"`
		Status     string `json:"status"`
	}
	_ = json.Unmarshal(env.Data, &created)
	if rec.Code != 201 || created.SecretHint != "6789" || created.Status != "unverified" {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	// The exact keys of a 201 body: no ciphertext, no tenant id, no key.
	var generic map[string]any
	_ = json.Unmarshal(env.Data, &generic)
	for k := range generic {
		switch k {
		case "id", "provider", "label", "secret_hint", "status", "last_checked_at", "last_check_code", "created_at":
		default:
			t.Fatalf("unexpected field %q in a connection", k)
		}
	}
	for _, step := range []struct{ method, path, body string }{
		{http.MethodGet, "/avatar-connections", ""},
		{http.MethodPost, "/avatar-connections/" + created.ID + "/check", `{}`},
		{http.MethodPost, "/avatar-connections", `{"provider":"simli","label":"x","api_key":"` + byokSecret + `"}`},                      // terms missing
		{http.MethodPost, "/avatar-connections", `{"provider":"runway","label":"x","api_key":"` + byokSecret + `","accept_terms":true}`}, // provider off
		{http.MethodPost, "/avatar-connections", `{"provider":"simli","label":"","api_key":"` + byokSecret + `","accept_terms":true}`},   // invalid
		{http.MethodPost, "/avatar-connections", `{"provider":"simli","label":"x","api_key":"` + byokSecret + `","accept_terms":true,"extra":1}`},
		{http.MethodDelete, "/avatar-connections/" + created.ID, ""},
		{http.MethodDelete, "/avatar-connections/" + created.ID, ""},
	} {
		rec := serveByok(svc, roles, step.method, byokTenantA, step.path, step.body)
		all.WriteString(rec.Body.String())
	}
	if strings.Contains(all.String(), "TOPSECRET") || strings.Contains(logs.String(), "TOPSECRET") {
		t.Fatalf("secret leaked.\nresponses: %s\nlogs: %s", all.String(), logs.String())
	}
	for _, row := range repo.rows {
		if bytes.Contains(row.Ciphertext, []byte("TOPSECRET")) {
			t.Fatal("secret stored in clear")
		}
	}
}

func TestBYOKCreateErrorsAndBodyLimits(t *testing.T) {
	svc := byokService(t, newByokRepo(), byokChecker{code: "ok"})
	roles := map[string]string{byokTenantA: "owner"}
	for name, tc := range map[string]struct {
		body   string
		status int
		code   string
	}{
		"terms":        {`{"provider":"simli","label":"x","api_key":"` + byokSecret + `","accept_terms":false}`, 400, "ACCEPT_TERMS_REQUIRED"},
		"provider off": {`{"provider":"runway","label":"x","api_key":"` + byokSecret + `","accept_terms":true}`, 400, "AVATAR_PROVIDER_NOT_AVAILABLE"},
		"bithuman":     {`{"provider":"bithuman","label":"x","api_key":"` + byokSecret + `","accept_terms":true}`, 400, "VALIDATION_FAILED"},
		"validation":   {`{"provider":"simli","label":"","api_key":"` + byokSecret + `","accept_terms":true}`, 400, "VALIDATION_FAILED"},
		"unknown":      {`{"provider":"simli","label":"x","api_key":"` + byokSecret + `","accept_terms":true,"role":"admin"}`, 400, "VALIDATION_FAILED"},
		"not json":     {`nope`, 400, "VALIDATION_FAILED"},
		"too big":      {`{"provider":"simli","label":"` + strings.Repeat("a", 5000) + `","api_key":"` + byokSecret + `","accept_terms":true}`, 400, "VALIDATION_FAILED"},
	} {
		rec := serveByok(svc, roles, http.MethodPost, byokTenantA, "/avatar-connections", tc.body)
		if rec.Code != tc.status || errCode(t, rec) != tc.code {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestBYOKRateLimitAndLimitAndCheckErrors(t *testing.T) {
	repo := newByokRepo()
	svc := byokService(t, repo, byokChecker{err: context.DeadlineExceeded})
	roles := map[string]string{byokTenantA: "admin"}
	var id string
	for i := 0; i < 10; i++ {
		rec := serveByok(svc, roles, http.MethodPost, byokTenantA, "/avatar-connections", createBody)
		if rec.Code != 201 {
			t.Fatalf("create %d: %d %s", i, rec.Code, rec.Body.String())
		}
		if i == 0 {
			var env byokEnvelope
			_ = json.Unmarshal(rec.Body.Bytes(), &env)
			var c struct{ ID string }
			_ = json.Unmarshal(env.Data, &c)
			id = c.ID
		}
	}
	rec := serveByok(svc, roles, http.MethodPost, byokTenantA, "/avatar-connections", createBody)
	if rec.Code != 429 || errCode(t, rec) != "RATE_LIMITED" || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("11th create: %d %s %v", rec.Code, rec.Body.String(), rec.Header())
	}
	// The Runtime being unreachable is 503 AVATAR_PROVIDER_UNAVAILABLE, never a 500 and never a stored result.
	rec = serveByok(svc, roles, http.MethodPost, byokTenantA, "/avatar-connections/"+id+"/check", "")
	if rec.Code != 503 || errCode(t, rec) != "AVATAR_PROVIDER_UNAVAILABLE" {
		t.Fatalf("check: %d %s", rec.Code, rec.Body.String())
	}
	rec = serveByok(svc, roles, http.MethodPost, byokTenantA, "/avatar-connections/not-a-uuid/check", "")
	if rec.Code != 404 || errCode(t, rec) != "AVATAR_CONNECTION_NOT_FOUND" {
		t.Fatalf("bad id: %d %s", rec.Code, rec.Body.String())
	}
	// delete twice
	if rec := serveByok(svc, roles, http.MethodDelete, byokTenantA, "/avatar-connections/"+id, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"affected_avatars":2`) {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if rec := serveByok(svc, roles, http.MethodDelete, byokTenantA, "/avatar-connections/"+id, ""); rec.Code != 404 {
		t.Fatalf("second delete: %d", rec.Code)
	}
}

func TestBYOKListShapeHasProviders(t *testing.T) {
	svc := byokService(t, newByokRepo(), byokChecker{})
	rec := serveByok(svc, map[string]string{byokTenantA: "operator"}, http.MethodGet, byokTenantA, "/avatar-connections", "")
	var env byokEnvelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	var data struct {
		Max       int `json:"max_connections"`
		Providers []struct {
			Provider        string `json:"provider"`
			Name            string `json:"name"`
			AvatarIDLabel   string `json:"avatar_id_label"`
			AvatarIDPattern string `json:"avatar_id_pattern"`
			HelpURL         string `json:"help_url"`
			Available       bool   `json:"available"`
			SecretLabel     string `json:"secret_label"`
			AvatarParams    []struct {
				Key      string `json:"key"`
				Required bool   `json:"required"`
				Options  []struct {
					Value string `json:"value"`
				} `json:"options"`
			} `json:"avatar_params"`
		}
		Connections []any
	}
	if err := json.Unmarshal(env.Data, &data); err != nil || data.Max != 5 || len(data.Providers) != 6 || data.Connections == nil || len(data.Connections) != 0 {
		t.Fatalf("shape: %s", rec.Body.String())
	}
	for _, p := range data.Providers {
		if p.Provider == "bithuman" {
			t.Fatalf("bithuman must not be listed: %+v", p)
		}
	}
	byName := map[string]int{}
	for i, p := range data.Providers {
		byName[p.Provider] = i
		if p.AvatarParams == nil || p.SecretLabel == "" {
			t.Fatalf("%s must carry secret_label and an avatar_params array: %s", p.Provider, rec.Body.String())
		}
	}
	runway := data.Providers[byName["runway"]]
	if runway.Available || runway.SecretLabel != "API secret" || len(runway.AvatarParams) != 1 || !runway.AvatarParams[0].Required ||
		runway.AvatarParams[0].Key != "kind" || len(runway.AvatarParams[0].Options) != 2 {
		t.Fatalf("runway entry: %+v", runway)
	}
	if tavus := data.Providers[byName["tavus"]]; tavus.Available || tavus.AvatarParams[0].Key != "pal_id" || tavus.AvatarParams[0].Required {
		t.Fatalf("tavus entry: %+v", tavus)
	}
}

func TestBYOKUnavailableConnectionOnStartMapsTo409(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	(&AIRuntimeHandler{}).writeError(rec, req, domain.ErrAvatarConnectionUnavailable)
	if rec.Code != 409 || errCode(t, rec) != "AVATAR_CONNECTION_UNAVAILABLE" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	for _, write := range []func(http.ResponseWriter, *http.Request, error){(&AIRuntimeHandler{}).writeError, writeBYOKError} {
		rec = httptest.NewRecorder()
		write(rec, req, domain.ErrAvatarPlanRequired)
		if rec.Code != 402 || errCode(t, rec) != "AVATAR_PLAN_REQUIRED" {
			t.Fatalf("plan required: %d %s", rec.Code, rec.Body.String())
		}
	}
	rec = httptest.NewRecorder()
	(&AIRuntimeHandler{}).writeError(rec, req, &usecase.AIRuntimeHTTPError{StatusCode: 402, Detail: "AVATAR_OUT_OF_CREDIT"})
	if rec.Code != 402 || errCode(t, rec) != "AVATAR_OUT_OF_CREDIT" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}
