package repository

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type isolatedFacebookCommentRepositories struct {
	inbox    *postgresCommentInboxRepository
	bindings *postgresLiveCommentBindingRepository
	db       *pgxpool.Pool
}

// This suite requires an explicitly named disposable loopback database. Each
// test receives a fresh schema and applies the production inbox, binding, and
// quarantine migrations; it never targets a shared or remote database.
func isolatedFacebookCommentRepositoriesForTest(t *testing.T) isolatedFacebookCommentRepositories {
	t.Helper()
	raw := os.Getenv("LIVENTO_FACEBOOK_COMMENT_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_FACEBOOK_COMMENT_TEST_DATABASE_URL for isolated PostgreSQL tests")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_facebook_comment_test" {
		t.Fatal("Facebook comment integration tests require a loopback livento_facebook_comment_test database")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := "facebook_comment_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	identifier := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanupCtx, "DROP SCHEMA "+identifier+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		CREATE EXTENSION IF NOT EXISTS pgcrypto;
		CREATE TABLE tenants (id UUID PRIMARY KEY);
		CREATE TABLE platform_connections (
			id UUID PRIMARY KEY,
			tenant_id UUID NOT NULL REFERENCES tenants(id),
			platform TEXT NOT NULL,
			external_account_id TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'active',
			updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
		);
		CREATE TABLE stream_sessions (
			id UUID PRIMARY KEY,
			tenant_id UUID NOT NULL REFERENCES tenants(id),
			platform TEXT NOT NULL,
			platform_connection_id UUID,
			platform_account_id TEXT NOT NULL,
			external_session_id TEXT,
			status TEXT NOT NULL,
			UNIQUE (tenant_id, id)
		);
		CREATE FUNCTION set_updated_at() RETURNS TRIGGER LANGUAGE plpgsql AS $$
		BEGIN NEW.updated_at = CURRENT_TIMESTAMP; RETURN NEW; END $$;`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"000028_platform_comment_inbox.up.sql",
		"000029_platform_live_comment_bindings.up.sql",
		"000042_facebook_comment_quarantine.up.sql",
	} {
		sql, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	return isolatedFacebookCommentRepositories{
		inbox:    &postgresCommentInboxRepository{db: pool},
		bindings: &postgresLiveCommentBindingRepository{db: pool},
		db:       pool,
	}
}

func TestPostgresFacebookCommentIntakeFencesWritesDeduplicatesAndQuarantines(t *testing.T) {
	repositories := isolatedFacebookCommentRepositoriesForTest(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenantID, connectionID, sessionID, bindingID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := repositories.db.Exec(ctx, "INSERT INTO tenants(id) VALUES($1)", tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := repositories.db.Exec(ctx, `
		INSERT INTO platform_connections(id, tenant_id, platform, external_account_id, status, updated_at)
		VALUES($1,$2,'facebook','page-1','active',$3)`, connectionID, tenantID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := repositories.db.Exec(ctx, `
		INSERT INTO stream_sessions(id, tenant_id, platform, platform_connection_id, platform_account_id, external_session_id, status)
		VALUES($1,$2,'facebook',$3,'page-1','live-1','live')`, sessionID, tenantID, connectionID); err != nil {
		t.Fatal(err)
	}
	claim := uuid.NewString()
	if _, err := repositories.db.Exec(ctx, `
		INSERT INTO platform_live_comment_bindings(
			id, tenant_id, session_id, platform_connection_id, platform, external_account_id,
			connection_revision_at, external_live_id, external_chat_id, state, enabled,
			next_poll_at, lease_owner, lease_token, lease_until, bound_at
		) VALUES($1,$2,$3,$4,'facebook','page-1',$5,'live-1','live-1','active',TRUE,$5,'worker',$6,$7,$5)`,
		bindingID, tenantID, sessionID, connectionID, now, claim, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	fence := domain.FacebookCommentIntakeFence{
		BindingID: bindingID, ClaimToken: claim, TenantID: tenantID, SessionID: sessionID,
		PlatformConnectionID: connectionID, ExternalAccountID: "page-1", ExternalLiveID: "live-1",
	}
	message := domain.NormalizedChatMessage{
		TenantID: tenantID, SessionID: sessionID, Platform: domain.PlatformFacebook,
		PlatformConnectionID: connectionID, PlatformAccountID: "page-1", PlatformMessageID: "comment-1",
		EventID: "comment-1", RequestID: "facebook-comment-1", IdempotencyKey: "facebook:live-1:comment-1",
		Source: "facebook_graph_api", Message: "xin chao", NormalizedText: "xin chao", ReceivedAt: now.Add(-time.Second),
		Metadata: map[string]any{"facebook_live_video_id": "live-1", "facebook_created_time": now.Add(-time.Second).Format(time.RFC3339Nano)},
	}
	first, created, err := repositories.inbox.StoreFacebookCanonical(ctx, message, fence)
	if err != nil || !created {
		t.Fatalf("first durable intake = %#v/%v/%v", first, created, err)
	}
	second, created, err := repositories.inbox.StoreFacebookCanonical(ctx, message, fence)
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("overlap/restart dedupe = %#v/%v/%v", second, created, err)
	}
	if err := repositories.bindings.CompleteFacebookPoll(ctx, bindingID, claim, "cursor-2", 3*time.Second, now); err != nil {
		t.Fatalf("complete authoritative poll: %v", err)
	}

	staleClaim := uuid.NewString()
	if _, err := repositories.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET lease_owner='worker', lease_token=$2, lease_until=$3
		WHERE id=$1`, bindingID, staleClaim, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := repositories.db.Exec(ctx, "UPDATE stream_sessions SET external_session_id='live-rebound' WHERE id=$1", sessionID); err != nil {
		t.Fatal(err)
	}
	staleFence := fence
	staleFence.ClaimToken = staleClaim
	if _, _, err := repositories.inbox.StoreFacebookCanonical(ctx, message, staleFence); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("rebound intake error = %v", err)
	}
	if err := repositories.bindings.CompleteFacebookPoll(ctx, bindingID, staleClaim, "must-not-advance", 3*time.Second, now); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("rebound cursor error = %v", err)
	}
	var count int
	var cursor string
	if err := repositories.db.QueryRow(ctx, "SELECT count(*) FROM platform_comment_inbox").Scan(&count); err != nil || count != 1 {
		t.Fatalf("rebound persisted inbox rows = %d/%v", count, err)
	}
	if err := repositories.db.QueryRow(ctx, "SELECT COALESCE(page_cursor, '') FROM platform_live_comment_bindings WHERE id=$1", bindingID).Scan(&cursor); err != nil || cursor != "cursor-2" {
		t.Fatalf("rebound cursor = %q/%v", cursor, err)
	}

	if _, err := repositories.db.Exec(ctx, "UPDATE stream_sessions SET external_session_id='live-1' WHERE id=$1", sessionID); err != nil {
		t.Fatal(err)
	}
	expiredClaim := uuid.NewString()
	if _, err := repositories.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET lease_token=$2, lease_until=$3 WHERE id=$1`, bindingID, expiredClaim, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	expiredFence := fence
	expiredFence.ClaimToken = expiredClaim
	if _, _, err := repositories.inbox.StoreFacebookCanonical(ctx, message, expiredFence); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("expired intake error = %v", err)
	}

	quarantineClaim := uuid.NewString()
	if _, err := repositories.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET lease_owner='worker', lease_token=$2, lease_until=$3 WHERE id=$1`, bindingID, quarantineClaim, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	quarantineFence := fence
	quarantineFence.ClaimToken = quarantineClaim
	poison := domain.FacebookCommentQuarantine{
		SourceCommentID: "poison-1", Message: "invalid timestamp", CreatedTimeRaw: "not-a-facebook-time",
		Reason: domain.FacebookCommentQuarantineInvalidCreatedTime,
	}
	if err := repositories.bindings.QuarantineFacebookComment(ctx, quarantineFence, poison, now); err != nil {
		t.Fatalf("quarantine poison comment: %v", err)
	}
	if err := repositories.bindings.QuarantineFacebookComment(ctx, quarantineFence, poison, now); err != nil {
		t.Fatalf("idempotent poison quarantine: %v", err)
	}
	poison.Message = "conflicting payload"
	if err := repositories.bindings.QuarantineFacebookComment(ctx, quarantineFence, poison, now); !errors.Is(err, domain.ErrFacebookCommentQuarantineConflict) {
		t.Fatalf("quarantine identity conflict = %v", err)
	}
	if err := repositories.db.QueryRow(ctx, "SELECT count(*) FROM facebook_comment_quarantine").Scan(&count); err != nil || count != 1 {
		t.Fatalf("quarantine rows = %d/%v", count, err)
	}
}
