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
	for _, reason := range []string{domain.FacebookCommentQuarantineOverLimit, domain.FacebookCommentQuarantineIdentityConflict} {
		bounded := domain.FacebookCommentQuarantine{
			SourceCommentID: "bounded-" + reason, AuthorID: "viewer-1", Message: strings.Repeat("ế", domain.FacebookCommentQuarantineMessageMaxRunes),
			CreatedTimeRaw: now.Format(time.RFC3339Nano), Reason: reason,
		}
		if err := repositories.bindings.QuarantineFacebookComment(ctx, quarantineFence, bounded, now); err != nil {
			t.Fatalf("%s quarantine: %v", reason, err)
		}
		if err := repositories.bindings.QuarantineFacebookComment(ctx, quarantineFence, bounded, now); err != nil {
			t.Fatalf("%s idempotent replay: %v", reason, err)
		}
		bounded.Message = "different content"
		if err := repositories.bindings.QuarantineFacebookComment(ctx, quarantineFence, bounded, now); !errors.Is(err, domain.ErrFacebookCommentQuarantineConflict) {
			t.Fatalf("%s different-content replay = %v", reason, err)
		}
		bounded.SourceCommentID += "-long"
		bounded.Message = strings.Repeat("a", domain.FacebookCommentQuarantineMessageMaxRunes+1)
		if err := repositories.bindings.QuarantineFacebookComment(ctx, quarantineFence, bounded, now); err == nil {
			t.Fatalf("%s accepted an unbounded message", reason)
		}
		// The database itself must also refuse an unbounded message.
		if _, err := repositories.db.Exec(ctx, `
			INSERT INTO facebook_comment_quarantine (
				tenant_id, session_id, binding_id, platform_connection_id, external_account_id,
				external_live_id, source_comment_id, message, reason, content_hash, observed_at)
			SELECT tenant_id, session_id, id, platform_connection_id, external_account_id,
				COALESCE(external_live_id, 'live'), 'db-long-'||$2::text, repeat('a', 257), $2, repeat('0', 64), now()
			FROM platform_live_comment_bindings WHERE id = $1`, bindingID, reason); err == nil {
			t.Fatalf("%s: database accepted a message over the bound", reason)
		}
	}
	if err := repositories.db.QueryRow(ctx, "SELECT count(*) FROM facebook_comment_quarantine").Scan(&count); err != nil || count != 3 {
		t.Fatalf("quarantine rows = %d/%v", count, err)
	}
}

// A transient failure moves a binding to backoff. Once genuinely due, a fresh
// claim must be able to ingest and move the cursor again; stale, premature,
// competing, and terminal claims must stay fenced.
func TestPostgresFacebookBackoffRetryResumesIntakeAndAdvancesCursor(t *testing.T) {
	repositories := isolatedFacebookCommentRepositoriesForTest(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenantID, connectionID, sessionID, bindingID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO tenants(id) VALUES($1)", []any{tenantID}},
		{`INSERT INTO platform_connections(id, tenant_id, platform, external_account_id, status, updated_at)
			VALUES($1,$2,'facebook','page-1','active',$3)`, []any{connectionID, tenantID, now}},
		{`INSERT INTO stream_sessions(id, tenant_id, platform, platform_connection_id, platform_account_id, external_session_id, status)
			VALUES($1,$2,'facebook',$3,'page-1','live-1','live')`, []any{sessionID, tenantID, connectionID}},
		{`INSERT INTO platform_live_comment_bindings(
			id, tenant_id, session_id, platform_connection_id, platform, external_account_id,
			connection_revision_at, external_live_id, external_chat_id, state, enabled,
			next_poll_at, page_cursor, bound_at
		) VALUES($1,$2,$3,$4,'facebook','page-1',$5,'live-1','live-1','active',TRUE,$5,'cursor-1',$5)`,
			[]any{bindingID, tenantID, sessionID, connectionID, now.Add(-time.Minute)}},
	} {
		if _, err := repositories.db.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	lease := 5 * time.Minute
	providerTime := now.Add(-time.Second)
	message := func(id, claim string) (domain.NormalizedChatMessage, domain.FacebookCommentIntakeFence) {
		return domain.NormalizedChatMessage{
				TenantID: tenantID, SessionID: sessionID, Platform: domain.PlatformFacebook,
				PlatformConnectionID: connectionID, PlatformAccountID: "page-1", PlatformMessageID: id,
				EventID: id, RequestID: "facebook-" + id, IdempotencyKey: "facebook:live-1:" + id,
				Source: "facebook_graph_api", Message: "xin chao " + id, NormalizedText: "xin chao " + id,
				ReceivedAt: providerTime,
				Metadata:   map[string]any{"facebook_live_video_id": "live-1", "facebook_created_time": providerTime.Format(time.RFC3339Nano)},
			}, domain.FacebookCommentIntakeFence{
				BindingID: bindingID, ClaimToken: claim, TenantID: tenantID, SessionID: sessionID,
				PlatformConnectionID: connectionID, ExternalAccountID: "page-1", ExternalLiveID: "live-1",
			}
	}
	bindingState := func() (state, cursor string, failures int) {
		t.Helper()
		if err := repositories.db.QueryRow(ctx, `
			SELECT state, COALESCE(page_cursor, ''), consecutive_failures
			FROM platform_live_comment_bindings WHERE id=$1`, bindingID).Scan(&state, &cursor, &failures); err != nil {
			t.Fatal(err)
		}
		return state, cursor, failures
	}

	// Transient failure: the first claim backs off for 30 seconds.
	first, firstClaim, err := repositories.bindings.ClaimFacebookDue(ctx, "worker-a", now, now.Add(lease))
	if err != nil || first == nil {
		t.Fatalf("initial claim = %#v/%v", first, err)
	}
	retryAt := now.Add(30 * time.Second)
	if err := repositories.bindings.MarkBackoff(ctx, bindingID, firstClaim, "facebook_comments_poll_failed", retryAt); err != nil {
		t.Fatalf("mark backoff: %v", err)
	}
	if state, cursor, failures := bindingState(); state != domain.LiveCommentBindingBackoff || cursor != "cursor-1" || failures != 1 {
		t.Fatalf("after backoff = %s/%s/%d", state, cursor, failures)
	}

	// Premature retry is not claimable, and the released claim cannot write.
	if early, _, err := repositories.bindings.ClaimFacebookDue(ctx, "worker-a", retryAt.Add(-time.Second), retryAt.Add(lease)); err != nil || early != nil {
		t.Fatalf("premature retry claim = %#v/%v", early, err)
	}
	staleMessage, staleFence := message("comment-stale", firstClaim)
	if _, _, err := repositories.inbox.StoreFacebookCanonical(ctx, staleMessage, staleFence); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("released claim intake error = %v", err)
	}
	if err := repositories.bindings.CompleteFacebookPoll(ctx, bindingID, firstClaim, "stale-cursor", 3*time.Second, now); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("released claim cursor error = %v", err)
	}

	// Competing collectors race for the due binding; exactly one wins.
	type claimResult struct {
		binding *domain.LiveCommentBinding
		token   string
		err     error
	}
	results := make(chan claimResult, 2)
	start := make(chan struct{})
	for _, worker := range []string{"worker-b", "worker-c"} {
		go func() {
			<-start
			binding, token, err := repositories.bindings.ClaimFacebookDue(ctx, worker, retryAt, retryAt.Add(lease))
			results <- claimResult{binding, token, err}
		}()
	}
	close(start)
	var retryClaim string
	winners := 0
	for range 2 {
		result := <-results
		if result.err != nil {
			t.Fatalf("competing claim: %v", result.err)
		}
		if result.binding != nil {
			winners++
			retryClaim = result.token
			if result.binding.State != domain.LiveCommentBindingBackoff || result.binding.PageCursor != "cursor-1" {
				t.Fatalf("retry claim binding = %#v", result.binding)
			}
		}
	}
	if winners != 1 {
		t.Fatalf("competing claim winners = %d", winners)
	}

	// The due retry resumes durable intake and cursor completion.
	retryMessage, retryFence := message("comment-retry", retryClaim)
	record, created, err := repositories.inbox.StoreFacebookCanonical(ctx, retryMessage, retryFence)
	if err != nil || !created || record == nil {
		t.Fatalf("retry intake = %#v/%v/%v", record, created, err)
	}
	if !record.CanonicalMessage.ReceivedAt.Equal(providerTime) {
		t.Fatalf("retry intake provider time = %s, want %s", record.CanonicalMessage.ReceivedAt, providerTime)
	}
	poison := domain.FacebookCommentQuarantine{
		SourceCommentID: "poison-retry", Message: "bad time", CreatedTimeRaw: "not-a-time",
		Reason: domain.FacebookCommentQuarantineInvalidCreatedTime,
	}
	if err := repositories.bindings.QuarantineFacebookComment(ctx, retryFence, poison, retryAt); err != nil {
		t.Fatalf("retry quarantine: %v", err)
	}
	if again, created, err := repositories.inbox.StoreFacebookCanonical(ctx, retryMessage, retryFence); err != nil || created || again.ID != record.ID {
		t.Fatalf("retry intake dedupe = %#v/%v/%v", again, created, err)
	}
	if err := repositories.bindings.CompleteFacebookPoll(ctx, bindingID, retryClaim, "cursor-2", 3*time.Second, retryAt); err != nil {
		t.Fatalf("retry cursor completion: %v", err)
	}
	if state, cursor, failures := bindingState(); state != domain.LiveCommentBindingActive || cursor != "cursor-2" || failures != 0 {
		t.Fatalf("after recovery = %s/%s/%d", state, cursor, failures)
	}
	// The completed retry claim is spent and cannot overwrite newer state.
	if err := repositories.bindings.CompleteFacebookPoll(ctx, bindingID, retryClaim, "replayed-cursor", 3*time.Second, retryAt); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("replayed retry cursor error = %v", err)
	}

	// Terminal state keeps a still-leased binding ineligible for writes.
	terminalClaim := uuid.NewString()
	if _, err := repositories.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET state='auth_required', lease_owner='worker', lease_token=$2, lease_until=$3 WHERE id=$1`,
		bindingID, terminalClaim, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	terminalMessage, terminalFence := message("comment-terminal", terminalClaim)
	if _, _, err := repositories.inbox.StoreFacebookCanonical(ctx, terminalMessage, terminalFence); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("terminal intake error = %v", err)
	}
	if err := repositories.bindings.CompleteFacebookPoll(ctx, bindingID, terminalClaim, "terminal-cursor", 3*time.Second, now); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("terminal cursor error = %v", err)
	}

	// A backoff binding on an ended session is neither claimable nor writable.
	endedClaim := uuid.NewString()
	if _, err := repositories.db.Exec(ctx, `
		UPDATE platform_live_comment_bindings
		SET state='backoff', lease_owner='worker', lease_token=$2, lease_until=$3 WHERE id=$1`,
		bindingID, endedClaim, time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := repositories.db.Exec(ctx, "UPDATE stream_sessions SET status='ended' WHERE id=$1", sessionID); err != nil {
		t.Fatal(err)
	}
	endedMessage, endedFence := message("comment-ended", endedClaim)
	if _, _, err := repositories.inbox.StoreFacebookCanonical(ctx, endedMessage, endedFence); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("ended-session intake error = %v", err)
	}
	if err := repositories.bindings.CompleteFacebookPoll(ctx, bindingID, endedClaim, "ended-cursor", 3*time.Second, now); !errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
		t.Fatalf("ended-session cursor error = %v", err)
	}
	if ended, _, err := repositories.bindings.ClaimFacebookDue(ctx, "worker-d", now.Add(time.Hour), now.Add(time.Hour+lease)); err != nil || ended != nil {
		t.Fatalf("ended-session claim = %#v/%v", ended, err)
	}

	var inboxRows int
	if err := repositories.db.QueryRow(ctx, "SELECT count(*) FROM platform_comment_inbox").Scan(&inboxRows); err != nil || inboxRows != 1 {
		t.Fatalf("inbox rows = %d/%v", inboxRows, err)
	}
	if _, cursor, _ := bindingState(); cursor != "cursor-2" {
		t.Fatalf("final cursor = %q", cursor)
	}
}
