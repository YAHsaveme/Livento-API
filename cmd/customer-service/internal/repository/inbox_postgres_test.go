package repository_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	delivery "github.com/livento/livento/cmd/customer-service/internal/delivery/http"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type inboxFixture struct {
	db                                   *pgxpool.Pool
	repo                                 *repository.PostgresRepository
	tenant, other, user, admin, outsider string
}

func inboxDB(t *testing.T) *inboxFixture {
	t.Helper()
	dsn := os.Getenv("LIVENTO_INBOX_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVENTO_INBOX_TEST_DATABASE_URL for isolated inbox proof")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Port() == "5432" || (u.Path != "/notifications_test" && u.Path != "/livento_notifications_verify" && u.Path != "/livento_m5_verify") {
		t.Fatal("inbox proof requires isolated loopback non5432 database")
	}
	db, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	f := &inboxFixture{db: db, repo: repository.NewPostgresRepository(db), tenant: uuid.NewString(), other: uuid.NewString(), user: uuid.NewString(), admin: uuid.NewString(), outsider: uuid.NewString()}
	for _, id := range []string{f.user, f.admin, f.outsider} {
		f.exec(t, `INSERT INTO users(id,email,password_hash,full_name) VALUES($1,$2,'fake','Inbox fixture')`, id, id+"@inbox.invalid")
	}
	for i, id := range []string{f.tenant, f.other} {
		owner := f.user
		if i == 1 {
			owner = f.outsider
		}
		f.exec(t, `INSERT INTO tenants(id,name,slug,created_by) VALUES($1,'Inbox fixture',$2,$3)`, id, "inbox-"+id, owner)
		f.exec(t, `INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'owner')`, id, owner)
	}
	f.exec(t, `INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'admin')`, f.tenant, f.admin)
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM tenants WHERE id IN ($1,$2)`, f.tenant, f.other)
		_, _ = db.Exec(context.Background(), `DELETE FROM users WHERE id IN ($1,$2,$3)`, f.user, f.admin, f.outsider)
		db.Close()
	})
	return f
}
func (f *inboxFixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := f.db.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}
func (f *inboxFixture) email(t *testing.T, tenant, user, key string) {
	t.Helper()
	f.exec(t, `INSERT INTO email_outbox(tenant_id,recipient_user_id,to_email,template,payload,dedupe_key) VALUES($1,$2,'fake@inbox.invalid','credit_granted','{"private":"never-copy-this"}'::jsonb,$3)`, tenant, user, key)
}

func TestOperationalInboxAtomicPrivatePagingAndRead(t *testing.T) {
	f := inboxDB(t)
	ctx := context.Background()
	tx, err := f.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO email_outbox(tenant_id,recipient_user_id,to_email,template,dedupe_key) VALUES($1,$2,'fake@inbox.invalid','credit_granted',$3)`, f.tenant, f.user, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM notification_inbox WHERE tenant_id=$1`, f.tenant).Scan(&count); err != nil || count != 1 {
		t.Fatalf("intent not in transaction: %d %v", count, err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := f.repo.ListInbox(ctx, f.tenant, f.user, 25, nil)
	if err != nil || len(first.Items) != 0 {
		t.Fatal("rolled-back email left inbox intent", err)
	}
	key := uuid.NewString()
	f.email(t, f.tenant, f.user, key)
	f.exec(t, `DELETE FROM email_outbox WHERE tenant_id=$1`, f.tenant)
	f.email(t, f.tenant, f.user, key) // replay after email payload retention
	f.email(t, f.tenant, f.user, uuid.NewString())
	f.email(t, f.tenant, f.user, uuid.NewString())
	f.email(t, f.tenant, f.admin, uuid.NewString())
	f.email(t, f.other, f.outsider, uuid.NewString())
	page, err := f.repo.ListInbox(ctx, f.tenant, f.user, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.NextCursor == "" || page.UnreadCount != 3 {
		t.Fatalf("private/dedupe page %+v", page)
	}
	encoded, _ := json.Marshal(page)
	if strings.Contains(string(encoded), "never-copy-this") || strings.Contains(string(encoded), "fake@inbox") {
		t.Fatal("email payload/address leaked")
	}
	cursor, err := domain.ParseInboxCursor(page.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.repo.ListInbox(ctx, f.tenant, f.user, 2, cursor)
	if err != nil || len(second.Items) != 1 || second.NextCursor != "" {
		t.Fatal("bad keyset page", err)
	}
	for _, item := range page.Items {
		if item.ID == second.Items[0].ID {
			t.Fatal("duplicate cursor page")
		}
	}
	read, err := f.repo.ReadInbox(ctx, f.tenant, f.user, page.Items[0].ID)
	if err != nil || read.UnreadCount != 2 {
		t.Fatal("read count", err)
	}
	replay, err := f.repo.ReadInbox(ctx, f.tenant, f.user, page.Items[0].ID)
	if err != nil || !read.ReadAt.Equal(replay.ReadAt) || replay.UnreadCount != 2 {
		t.Fatal("read is not idempotent", err)
	}
	var readers sync.WaitGroup
	results := make(chan *domain.InboxReadResult, 8)
	errorsSeen := make(chan error, 8)
	for range 8 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			result, readErr := f.repo.ReadInbox(ctx, f.tenant, f.user, page.Items[1].ID)
			if readErr != nil {
				errorsSeen <- readErr
			} else {
				results <- result
			}
		}()
	}
	readers.Wait()
	close(results)
	close(errorsSeen)
	for readErr := range errorsSeen {
		t.Fatal(readErr)
	}
	var firstRead *domain.InboxReadResult
	for result := range results {
		if firstRead == nil {
			firstRead = result
		}
		if !result.ReadAt.Equal(firstRead.ReadAt) || result.UnreadCount != 1 {
			t.Fatal("concurrent reads changed read time/count")
		}
	}
	otherPage, err := f.repo.ListInbox(ctx, f.tenant, f.admin, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.repo.ReadInbox(ctx, f.tenant, f.user, otherPage.Items[0].ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatal("read another recipient", err)
	}
	if _, err = f.repo.ListInbox(ctx, f.other, f.user, 10, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatal("read other tenant", err)
	}
	f.exec(t, `DELETE FROM tenant_members WHERE tenant_id=$1 AND user_id=$2`, f.tenant, f.user)
	if _, err = f.repo.ListInbox(ctx, f.tenant, f.user, 10, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatal("revoked member read inbox", err)
	}
}

func TestOperationalInboxExpiryDedupeResolveAndNoSecrets(t *testing.T) {
	f := inboxDB(t)
	ctx := context.Background()
	id := uuid.NewString()
	f.exec(t, `INSERT INTO platform_connections(id,tenant_id,platform,external_account_id,account_name,access_token,token_expires_at) VALUES($1,$2,'facebook',$3,'Page fixture','never-return-token',CURRENT_TIMESTAMP+interval '2 days')`, id, f.tenant, id)
	if _, err := f.repo.ReconcileInboxConnections(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.ReconcileInboxConnections(ctx, ""); err != nil {
		t.Fatal(err)
	}
	page, err := f.repo.ListInbox(ctx, f.tenant, f.user, 10, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].Kind != "facebook_expiring" {
		t.Fatal("expiry notice missing", err)
	}
	data, _ := json.Marshal(page)
	if strings.Contains(string(data), "never-return-token") {
		t.Fatal("connection token leaked")
	}
	f.exec(t, `UPDATE platform_connections SET token_expires_at=CURRENT_TIMESTAMP-interval '1 hour' WHERE id=$1`, id)
	if _, err = f.repo.ReconcileInboxConnections(ctx, ""); err != nil {
		t.Fatal(err)
	}
	page, err = f.repo.ListInbox(ctx, f.tenant, f.user, 10, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].Kind != "facebook_expired" {
		t.Fatal("expired notice did not supersede old warning", err)
	}
	f.exec(t, `UPDATE platform_connections SET token_expires_at=CURRENT_TIMESTAMP+interval '30 days',status='active' WHERE id=$1`, id)
	if _, err = f.repo.ReconcileInboxConnections(ctx, ""); err != nil {
		t.Fatal(err)
	}
	page, err = f.repo.ListInbox(ctx, f.tenant, f.user, 10, nil)
	if err != nil || len(page.Items) != 0 || page.UnreadCount != 0 {
		t.Fatal("reconnected Page still alerts", err)
	}
}

func TestOperationalInboxRecipientRLSSupportsRestrictedRole(t *testing.T) {
	f := inboxDB(t)
	ctx := context.Background()
	f.email(t, f.tenant, f.user, uuid.NewString())
	f.email(t, f.tenant, f.admin, uuid.NewString())
	role := "inbox_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{role}.Sanitize()
	f.exec(t, `CREATE ROLE `+quoted+` NOLOGIN NOSUPERUSER NOBYPASSRLS`)
	f.exec(t, `GRANT SELECT,UPDATE(read_at) ON notification_inbox TO `+quoted)
	f.exec(t, `GRANT SELECT(tenant_id,user_id) ON tenant_members TO `+quoted)
	f.exec(t, `GRANT SELECT(id,is_active) ON users TO `+quoted)
	conn, err := f.db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	defer func() {
		_, _ = conn.Exec(ctx, `RESET ROLE`)
		_, _ = f.db.Exec(ctx, `DROP OWNED BY `+quoted)
		_, _ = f.db.Exec(ctx, `DROP ROLE `+quoted)
	}()
	if _, err = conn.Exec(ctx, `SET ROLE `+quoted); err != nil {
		t.Fatal(err)
	}
	repo := repository.NewPostgresRepository(conn)
	page, err := repo.ListInbox(ctx, f.tenant, f.user, 10, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatal("restricted recipient query failed", err)
	}
	if _, err = repo.ReadInbox(ctx, f.tenant, f.user, page.Items[0].ID); err != nil {
		t.Fatal("restricted recipient read failed", err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_tenant',$1,true),set_config('app.current_user_id',$2,true)`, f.tenant, f.user); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM notification_inbox`).Scan(&count); err != nil || count != 1 {
		t.Fatal("RLS exposed other recipient", err)
	}
}

func TestOperationalInboxHTTPFeatureGateAndIsolation(t *testing.T) {
	f := inboxDB(t)
	f.email(t, f.tenant, f.user, uuid.NewString())
	uc := usecase.NewCustomerUsecase(f.repo, nil, nil, nil, usecase.Config{})
	router := chi.NewRouter()
	cfg := config.JWTConfig{Secret: "isolated-notification-test-key", RequireTokenType: true, RequireAccountVerification: true}
	delivery.NewHandler(uc, cfg).RegisterRoutes(router)
	claims := middleware.Claims{UserID: f.user, TokenType: "access", EmailVerified: true, LegalVersion: "2026-10-21", TenantIDs: []string{f.tenant, f.other}, TenantRoles: map[string]string{f.tenant: "owner", f.other: "owner"}, RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	request := func(path string, want int) {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("HTTP got%d want%d: %s", res.Code, want, res.Body.String())
		}
	}
	t.Setenv("LIVENTO_NOTIFICATION_INBOX_ENABLED", "false")
	request("/api/v1/workspaces/"+f.tenant+"/notifications/", 503)
	t.Setenv("LIVENTO_NOTIFICATION_INBOX_ENABLED", "true")
	request("/api/v1/workspaces/"+f.tenant+"/notifications/", 200)
	request("/api/v1/workspaces/"+f.tenant+"/notifications", 200)
	request("/api/v1/workspaces/"+f.other+"/notifications/", 403)
	request("/api/v1/workspaces/"+f.tenant+"/notifications/?limit=1&limit=2", 400)
	request("/api/v1/workspaces/"+f.tenant+"/notifications/?cursor=invalid", 400)

	page, err := f.repo.ListInbox(context.Background(), f.tenant, f.user, 10, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatal("HTTP read fixture missing", err)
	}
	f.email(t, f.tenant, f.admin, uuid.NewString())
	adminPage, err := f.repo.ListInbox(context.Background(), f.tenant, f.admin, 10, nil)
	if err != nil || len(adminPage.Items) != 1 {
		t.Fatal("other recipient fixture missing", err)
	}
	for _, c := range []struct {
		id, body, query string
		want            int
	}{
		{page.Items[0].ID, "", "", 200}, {page.Items[0].ID, "", "", 200},
		{adminPage.Items[0].ID, "", "", 404}, {page.Items[0].ID, "{}", "", 400},
		{page.Items[0].ID, "", "?recipient_user_id=" + f.admin, 400},
	} {
		req := httptest.NewRequest("PUT", "/api/v1/workspaces/"+f.tenant+"/notifications/"+c.id+"/read"+c.query, strings.NewReader(c.body))
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != c.want {
			t.Fatalf("HTTP PUT got %d want %d: %s", res.Code, c.want, res.Body.String())
		}
		if res.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("private read cacheable")
		}
	}
}

func TestOperationalInboxRestoresWarningAfterRoleRestored(t *testing.T) {
	f := inboxDB(t)
	ctx := context.Background()
	id := uuid.NewString()
	f.exec(t, `INSERT INTO platform_connections(id,tenant_id,platform,external_account_id,account_name,access_token,token_expires_at) VALUES($1,$2,'facebook',$3,'QA Page','fake',CURRENT_TIMESTAMP+interval '2 days')`, id, f.tenant, id)
	scan := func() {
		t.Helper()
		if _, err := f.repo.ReconcileInboxConnections(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	scan()
	before, err := f.repo.ListInbox(ctx, f.tenant, f.admin, 10, nil)
	if err != nil || len(before.Items) != 1 {
		t.Fatal("setup warning missing", err)
	}
	f.exec(t, `UPDATE tenant_members SET role='viewer' WHERE tenant_id=$1 AND user_id=$2`, f.tenant, f.admin)
	scan()
	f.exec(t, `UPDATE tenant_members SET role='admin' WHERE tenant_id=$1 AND user_id=$2`, f.tenant, f.admin)
	scan()
	after, err := f.repo.ListInbox(ctx, f.tenant, f.admin, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Items) != 1 {
		t.Fatalf("restored admin must see exactly one current alert, got%d", len(after.Items))
	}
	if after.Items[0].ReadAt != nil {
		t.Fatal("restored warning must be unread")
	}
	// An already-active alert is neither duplicated nor made unread again by later scans.
	if _, err = f.repo.ReadInbox(ctx, f.tenant, f.admin, after.Items[0].ID); err != nil {
		t.Fatal(err)
	}
	scan()
	scan()
	final, err := f.repo.ListInbox(ctx, f.tenant, f.admin, 10, nil)
	if err != nil || len(final.Items) != 1 || final.Items[0].ReadAt == nil {
		t.Fatal("active alert must stay single and keep read state", err)
	}
}
