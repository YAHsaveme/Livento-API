package httpdelivery_test

import (
	"bytes"
	"encoding/json"
	"errors"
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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	httpdelivery "github.com/livento/livento/cmd/stream-service/internal/delivery/http"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/repository"
	"github.com/livento/livento/cmd/stream-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

// This suite drives the real stream-service router, auth/workspace/role
// middleware, usecase and PostgreSQL repository against a disposable database
// that already has the migration chain applied (see the P0-FB-012 harness).
type facebookSessionEnv struct {
	t        *testing.T
	db       *pgxpool.Pool
	repo     domain.StreamRepository
	server   *httptest.Server
	secret   string
	tenantA  string
	tenantB  string
	hostA    string
	configA  string
	owner    string
	admin    string
	member   string
	outsider string
}

func newFacebookSessionEnv(t *testing.T) *facebookSessionEnv {
	t.Helper()
	raw := os.Getenv("LIVENTO_STREAM_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_STREAM_TEST_DATABASE_URL for isolated PostgreSQL HTTP integration tests")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_p0_fb_012_test" {
		t.Fatal("stream HTTP integration tests require a loopback livento_p0_fb_012_test database")
	}
	db, err := pgxpool.New(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)

	env := &facebookSessionEnv{
		t: t, db: db, repo: repository.NewPostgresStreamRepository(db),
		secret:  uuid.NewString() + uuid.NewString(),
		tenantA: uuid.NewString(), tenantB: uuid.NewString(),
		hostA: uuid.NewString(), configA: uuid.NewString(),
		owner: uuid.NewString(), admin: uuid.NewString(), member: uuid.NewString(), outsider: uuid.NewString(),
	}
	hostB, configB := uuid.NewString(), uuid.NewString()
	for _, user := range []string{env.owner, env.admin, env.member, env.outsider} {
		env.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, user, user+"@p0-fb-012.test")
	}
	env.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'A', $4, $3), ($2, 'B', $5, $3)`, env.tenantA, env.tenantB, env.owner, "a-"+env.tenantA, "b-"+env.tenantB)
	env.exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'host-a'), ($3, $4, 'host-b')`, env.hostA, env.tenantA, hostB, env.tenantB)
	env.exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active'), ($4, $5, $6, 1, 'active')`,
		env.configA, env.hostA, env.tenantA, configB, hostB, env.tenantB)

	router := chi.NewRouter()
	router.Use(middleware.RequestID)
	router.Use(middleware.Recovery(slog.New(slog.NewTextHandler(io.Discard, nil))))
	streamUsecase := usecase.NewStreamUsecase(env.repo, usecase.NewLoggingPublisher(slog.New(slog.NewTextHandler(io.Discard, nil))), nil, usecase.Options{})
	httpdelivery.NewStreamHandler(streamUsecase, config.JWTConfig{Secret: env.secret}).RegisterRoutes(router)
	env.server = httptest.NewServer(router)
	t.Cleanup(env.server.Close)
	return env
}

func (e *facebookSessionEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.t.Context(), sql, args...); err != nil {
		e.t.Fatalf("fixture %q: %v", sql, err)
	}
}

func (e *facebookSessionEnv) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(e.t.Context(), sql, args...).Scan(&n); err != nil {
		e.t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func (e *facebookSessionEnv) connection(tenantID, platform, pageID, status string, expiresAt time.Time) string {
	e.t.Helper()
	id := uuid.NewString()
	e.exec(`INSERT INTO platform_connections (id, tenant_id, platform, external_account_id, account_name, status, token_expires_at)
		VALUES ($1, $2, $3, $4, 'Local fake Page', $5, $6)`, id, tenantID, platform, pageID, status, expiresAt)
	return id
}

func (e *facebookSessionEnv) token(userID string, roles map[string]string) string {
	e.t.Helper()
	tenants := make([]string, 0, len(roles))
	for tenant := range roles {
		tenants = append(tenants, tenant)
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, middleware.Claims{
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		TokenType:        "access", UserID: userID, TenantIDs: tenants, TenantRoles: roles,
	}).SignedString([]byte(e.secret))
	if err != nil {
		e.t.Fatal(err)
	}
	return signed
}

type apiResult struct {
	status int
	data   domain.StreamSession
	code   string
}

func (e *facebookSessionEnv) call(method, path, token, idempotencyKey string, body any) apiResult {
	e.t.Helper()
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(e.t.Context(), method, e.server.URL+path, payload)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	result := apiResult{status: resp.StatusCode}
	var envelope struct {
		Data  json.RawMessage `json:"data"`
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) == nil {
		if envelope.Error != nil {
			result.code = envelope.Error.Code
		}
		if len(envelope.Data) > 0 {
			_ = json.Unmarshal(envelope.Data, &result.data)
		}
	}
	if resp.StatusCode >= 500 {
		e.t.Fatalf("%s %s returned %d: %s", method, path, resp.StatusCode, raw)
	}
	return result
}

func (e *facebookSessionEnv) facebookBody(connectionID, pageID string) map[string]any {
	return map[string]any{
		"ai_host_id": e.hostA, "ai_host_config_id": e.configA, "title": "Facebook guided launch",
		"platform": "facebook", "platform_account_id": pageID, "platform_connection_id": connectionID,
		"scheduled_start_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"scheduled_end_at":   time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339),
		"metadata": map[string]any{
			"custom_note": "keep me", "tenant_id": "forged", "platform_connection_id": "forged", "page_id": "forged",
			"facebook_provisioning": map[string]any{"runnable": true, "media_ready": true, "connection_id": "forged"},
		},
	}
}

func assertTruthfulProvisioning(t *testing.T, label string, metadata map[string]any, connectionID, pageID string) {
	t.Helper()
	for _, key := range []string{"tenant_id", "platform_connection_id", "page_id"} {
		if _, exists := metadata[key]; exists {
			t.Fatalf("%s: forged %s survived: %#v", label, key, metadata)
		}
	}
	provisioning, _ := metadata["facebook_provisioning"].(map[string]any)
	if provisioning["connection_id"] != connectionID || provisioning["page_id"] != pageID {
		t.Fatalf("%s: provisioning binding = %#v", label, provisioning)
	}
	for _, key := range []string{"runtime_ready", "media_ready", "viewer_ready", "runnable"} {
		if provisioning[key] != nil {
			t.Fatalf("%s: %s = %#v, want omitted", label, key, provisioning[key])
		}
	}
}

func TestFacebookSessionProvisioningOverHTTPAndPostgres(t *testing.T) {
	e := newFacebookSessionEnv(t)
	future := time.Now().Add(24 * time.Hour)
	page := "page-" + uuid.NewString()
	good := e.connection(e.tenantA, "facebook", page, "active", future)
	ownerToken := e.token(e.owner, map[string]string{e.tenantA: "owner"})
	adminToken := e.token(e.admin, map[string]string{e.tenantA: "admin"})
	streams := "/workspaces/" + e.tenantA + "/streams/"

	// Authorization: Member and wrong-tenant callers never reach the usecase.
	if r := e.call(http.MethodPost, streams, e.token(e.member, map[string]string{e.tenantA: "member"}), "member-key", e.facebookBody(good, page)); r.status != http.StatusForbidden {
		t.Fatalf("member create status = %d, want 403", r.status)
	}
	if r := e.call(http.MethodPost, streams, e.token(e.outsider, map[string]string{e.tenantB: "owner"}), "outsider-key", e.facebookBody(good, page)); r.status != http.StatusForbidden {
		t.Fatalf("wrong-tenant create status = %d, want 403", r.status)
	}

	// Connection rejection matrix: intentional 4xx, never a stored session.
	expiredPage, revokedPage, tiktokPage, foreignPage := "page-"+uuid.NewString(), "page-"+uuid.NewString(), "tiktok-"+uuid.NewString(), "page-"+uuid.NewString()
	cases := []struct {
		name, connection, page string
		want                   int
	}{
		{"missing", "", page, http.StatusBadRequest},
		{"malformed", "not-a-uuid", page, http.StatusBadRequest},
		{"unknown", uuid.NewString(), page, http.StatusForbidden},
		{"expired", e.connection(e.tenantA, "facebook", expiredPage, "active", time.Now().Add(-time.Hour)), expiredPage, http.StatusForbidden},
		{"revoked", e.connection(e.tenantA, "facebook", revokedPage, "disconnected", future), revokedPage, http.StatusForbidden},
		{"wrong platform", e.connection(e.tenantA, "tiktok", tiktokPage, "active", future), tiktokPage, http.StatusForbidden},
		{"cross tenant", e.connection(e.tenantB, "facebook", foreignPage, "active", future), foreignPage, http.StatusForbidden},
		{"wrong Page", good, "page-other", http.StatusForbidden},
	}
	for _, tc := range cases {
		if r := e.call(http.MethodPost, streams, ownerToken, "reject-"+tc.name, e.facebookBody(tc.connection, tc.page)); r.status != tc.want {
			t.Fatalf("%s connection status = %d (%s), want %d", tc.name, r.status, r.code, tc.want)
		}
	}
	autoStart := e.facebookBody(good, page)
	autoStart["auto_start"] = true
	if r := e.call(http.MethodPost, streams, ownerToken, "reject-auto-start", autoStart); r.status != http.StatusBadRequest {
		t.Fatalf("Facebook auto_start create status = %d, want 400", r.status)
	}
	if n := e.count(`SELECT count(*) FROM stream_sessions WHERE tenant_id = $1`, e.tenantA); n != 0 {
		t.Fatalf("rejected creates persisted %d sessions", n)
	}

	// Owner happy path, then idempotent replay and same-key conflict.
	created := e.call(http.MethodPost, streams, ownerToken, "facebook-create-1", e.facebookBody(good, page))
	if created.status != http.StatusCreated {
		t.Fatalf("owner create status = %d (%s), want 201", created.status, created.code)
	}
	session := created.data
	if session.TenantID != e.tenantA || session.PlatformConnectionID != good || session.PlatformAccountID != page || session.Platform != "facebook" || session.AutoStart {
		t.Fatalf("created session = %+v, want server-owned tenant/connection/Page and no auto-start", session)
	}
	if session.Metadata["custom_note"] != "keep me" {
		t.Fatalf("editable metadata lost: %#v", session.Metadata)
	}
	assertTruthfulProvisioning(t, "create response", session.Metadata, good, page)

	replay := e.call(http.MethodPost, streams, ownerToken, "facebook-create-1", e.facebookBody(good, page))
	if replay.data.ID != session.ID {
		t.Fatalf("replay status %d session %q, want original %q", replay.status, replay.data.ID, session.ID)
	}
	conflicting := e.facebookBody(good, page)
	conflicting["title"] = "different"
	if r := e.call(http.MethodPost, streams, ownerToken, "facebook-create-1", conflicting); r.status != http.StatusConflict || r.code != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("same-key conflicting replay = %d %s, want 409 IDEMPOTENCY_CONFLICT", r.status, r.code)
	}

	var dbTenant, dbConnection, dbPage, dbPlatform, dbCreatedBy string
	var dbAutoStart bool
	var dbMetadata map[string]any
	if err := e.db.QueryRow(t.Context(), `SELECT tenant_id::text, platform_connection_id::text, platform_account_id, platform, auto_start, created_by, metadata
		FROM stream_sessions WHERE tenant_id = $1`, e.tenantA).Scan(&dbTenant, &dbConnection, &dbPage, &dbPlatform, &dbAutoStart, &dbCreatedBy, &dbMetadata); err != nil {
		t.Fatalf("expected exactly one persisted session: %v", err)
	}
	if dbTenant != e.tenantA || dbConnection != good || dbPage != page || dbPlatform != "facebook" || dbAutoStart || dbCreatedBy != e.owner {
		t.Fatalf("persisted row = %s/%s/%s/%s auto=%v by=%s", dbTenant, dbConnection, dbPage, dbPlatform, dbAutoStart, dbCreatedBy)
	}
	assertTruthfulProvisioning(t, "persisted row", dbMetadata, good, page)

	var eventActor, eventTo string
	var eventFrom *string
	var eventMetadata map[string]any
	if err := e.db.QueryRow(t.Context(), `SELECT actor_id, from_status, to_status, metadata FROM stream_session_status_events
		WHERE session_id = $1 AND reason = 'facebook_session_provisioned'`, session.ID).Scan(&eventActor, &eventFrom, &eventTo, &eventMetadata); err != nil {
		t.Fatalf("expected exactly one provisioning audit event: %v", err)
	}
	if eventActor != e.owner || eventFrom != nil || eventTo != string(domain.StatusScheduled) || eventMetadata["platform_connection_id"] != good || eventMetadata["runnable"] != false {
		t.Fatalf("audit event actor=%s from=%v to=%s metadata=%#v", eventActor, eventFrom, eventTo, eventMetadata)
	}
	if n := e.count(`SELECT count(*) FROM stream_sessions WHERE tenant_id = $1`, e.tenantA); n != 1 {
		t.Fatalf("sessions after replay = %d, want 1", n)
	}
	if n := e.count(`SELECT count(*) FROM stream_session_status_events WHERE tenant_id = $1 AND reason = 'facebook_session_provisioned'`, e.tenantA); n != 1 {
		t.Fatalf("provisioning audit events after replay = %d, want 1", n)
	}

	// Admin may also provision.
	adminPage := "page-" + uuid.NewString()
	adminConnection := e.connection(e.tenantA, "facebook", adminPage, "active", future)
	if r := e.call(http.MethodPost, streams, adminToken, "facebook-create-admin", e.facebookBody(adminConnection, adminPage)); r.status != http.StatusCreated || r.data.CreatedBy != e.admin {
		t.Fatalf("admin create = %d by %q, want 201 by admin", r.status, r.data.CreatedBy)
	}

	// REV-001: PATCH cannot forge server-owned metadata.
	forged := e.call(http.MethodPatch, streams+session.ID, ownerToken, "", map[string]any{"metadata": map[string]any{
		"custom_note": "edited", "tenant_id": e.tenantB, "page_id": "forged",
		"facebook_provisioning": map[string]any{"connection_id": "forged", "page_id": "forged", "runtime_ready": true, "media_ready": true, "viewer_ready": true, "runnable": true},
	}})
	if forged.status != http.StatusOK || forged.data.Metadata["custom_note"] != "edited" {
		t.Fatalf("forged PATCH = %d %#v", forged.status, forged.data.Metadata)
	}
	assertTruthfulProvisioning(t, "PATCH response", forged.data.Metadata, good, page)
	if err := e.db.QueryRow(t.Context(), `SELECT metadata FROM stream_sessions WHERE id = $1`, session.ID).Scan(&dbMetadata); err != nil {
		t.Fatal(err)
	}
	assertTruthfulProvisioning(t, "PATCH persisted", dbMetadata, good, page)

	// Provisioning alone cannot start: a usable 009 binding is required.
	if r := e.call(http.MethodPost, streams+session.ID+"/start", ownerToken, "", map[string]any{}); r.status != http.StatusConflict || r.code != "FACEBOOK_LIVE_BINDING_REQUIRED" {
		t.Fatalf("Facebook start = %d %s, want binding-required conflict", r.status, r.code)
	}

	// TikTok regression: historical omitted connection keeps auto-start; a
	// nonempty connection is invalid input instead of a new binding surface.
	tiktok := map[string]any{
		"ai_host_id": e.hostA, "ai_host_config_id": e.configA, "title": "TikTok launch", "platform_account_id": "tiktok-account",
		"scheduled_start_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}
	tiktokCreated := e.call(http.MethodPost, streams, ownerToken, "tiktok-create", tiktok)
	if tiktokCreated.status != http.StatusCreated || tiktokCreated.data.Platform != "tiktok" || !tiktokCreated.data.AutoStart || tiktokCreated.data.PlatformConnectionID != "" {
		t.Fatalf("TikTok create = %d %+v", tiktokCreated.status, tiktokCreated.data)
	}
	for name, connection := range map[string]string{"valid": good, "malformed": "not-a-uuid", "foreign": uuid.NewString()} {
		tiktok["platform_connection_id"] = connection
		if r := e.call(http.MethodPost, streams, ownerToken, "tiktok-connection-"+name, tiktok); r.status != http.StatusBadRequest {
			t.Fatalf("TikTok %s platform_connection_id status = %d, want 400", name, r.status)
		}
	}
	claimed, err := e.repo.ClaimSessionsForPreparation(t.Context(), time.Now(), time.Now().Add(2*time.Hour), 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range claimed {
		if c.Platform == domain.PlatformFacebook {
			t.Fatalf("scheduler auto-started Facebook session %s", c.ID)
		}
	}
	if n := e.count(`SELECT count(*) FROM stream_sessions WHERE id = $1 AND status = 'scheduled'`, session.ID); n != 1 {
		t.Fatal("Facebook session left scheduled state through auto-start")
	}

	// REV-003: unrelated edits after revocation/expiry succeed without
	// restoring authority; real binding changes stay fenced.
	e.exec(`UPDATE platform_connections SET status = 'disconnected', disconnected_at = CURRENT_TIMESTAMP WHERE id = $1`, good)
	renamed := e.call(http.MethodPatch, streams+session.ID, ownerToken, "", map[string]any{"title": "Renamed after revoke"})
	if renamed.status != http.StatusOK || renamed.data.Title != "Renamed after revoke" {
		t.Fatalf("title-only PATCH after revocation = %d %s", renamed.status, renamed.code)
	}
	assertTruthfulProvisioning(t, "PATCH after revoke", renamed.data.Metadata, good, page)
	e.exec(`UPDATE platform_connections SET status = 'active', token_expires_at = CURRENT_TIMESTAMP - INTERVAL '1 minute' WHERE id = $1`, good)
	rescheduled := e.call(http.MethodPost, streams+session.ID+"/schedule", ownerToken, "", map[string]any{
		"scheduled_start_at": time.Now().Add(90 * time.Minute).UTC().Format(time.RFC3339),
		"scheduled_end_at":   time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339),
	})
	if rescheduled.status != http.StatusOK || rescheduled.data.AutoStart {
		t.Fatalf("schedule-only update after expiry = %d %s auto=%v", rescheduled.status, rescheduled.code, rescheduled.data.AutoStart)
	}
	if r := e.call(http.MethodPost, streams+session.ID+"/start", ownerToken, "", map[string]any{}); r.status != http.StatusForbidden {
		t.Fatalf("start after stale edit status = %d, want 403", r.status)
	}
	if r := e.call(http.MethodPatch, streams+session.ID, ownerToken, "", map[string]any{"platform_account_id": "page-other"}); r.status != http.StatusForbidden {
		t.Fatalf("binding mutation PATCH status = %d, want 403", r.status)
	}
	if n := e.count(`SELECT count(*) FROM stream_sessions WHERE id = $1 AND platform_account_id = $2 AND platform_connection_id = $3`, session.ID, page, good); n != 1 {
		t.Fatal("binding changed after rejected mutation")
	}
}

func TestFacebookBindingTriggerDirectWrites(t *testing.T) {
	e := newFacebookSessionEnv(t)
	page := "page-" + uuid.NewString()
	good := e.connection(e.tenantA, "facebook", page, "active", time.Now().Add(24*time.Hour))
	insert := func(platform, account string, connection any) error {
		_, err := e.db.Exec(t.Context(), `INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform, platform_account_id, platform_connection_id, status, auto_start, scheduled_start_at)
			VALUES ($1, $2, $3, $4, 'direct', $5, $6, $7, 'scheduled', FALSE, CURRENT_TIMESTAMP + INTERVAL '1 hour')`,
			uuid.NewString(), e.tenantA, e.hostA, e.configA, platform, account, connection)
		return err
	}
	violation := func(label string, err error) {
		t.Helper()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || (pgErr.Code != "23514" && pgErr.Code != "23503") {
			t.Fatalf("%s: err = %v, want binding constraint violation", label, err)
		}
	}
	if err := insert("facebook", page, good); err != nil {
		t.Fatalf("valid direct insert: %v", err)
	}
	violation("wrong Page insert", insert("facebook", "page-other", good))
	violation("unbound insert", insert("facebook", page, nil))
	if err := insert("tiktok", "tiktok-account", nil); err != nil {
		t.Fatalf("TikTok direct insert: %v", err)
	}

	e.exec(`UPDATE platform_connections SET status = 'disconnected' WHERE id = $1`, good)
	e.exec(`UPDATE stream_sessions SET title = 'direct rename', platform_account_id = platform_account_id, platform_connection_id = platform_connection_id WHERE tenant_id = $1`, e.tenantA)
	_, err := e.db.Exec(t.Context(), `UPDATE stream_sessions SET platform_account_id = 'page-other' WHERE tenant_id = $1 AND platform = 'facebook'`, e.tenantA)
	violation("Page mutation on revoked binding", err)
	_, err = e.db.Exec(t.Context(), `UPDATE stream_sessions SET platform = 'facebook', platform_account_id = $2, platform_connection_id = $3 WHERE tenant_id = $1 AND platform = 'tiktok'`, e.tenantA, page, good)
	violation("TikTok row rebound to revoked connection", err)
	e.exec(`UPDATE stream_sessions SET priority = priority + 1 WHERE tenant_id = $1 AND platform = 'tiktok'`, e.tenantA)
}
