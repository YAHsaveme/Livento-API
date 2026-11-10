package repository

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/credential"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

// This suite only permits an explicitly named, disposable loopback database.
// It applies the real webhook migrations inside a uniquely created schema.
func isolatedTikTokRepository(t *testing.T) *postgresPlatformRepo {
	t.Helper()
	raw := os.Getenv("LIVENTO_WEBHOOK_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_WEBHOOK_TEST_DATABASE_URL for isolated PostgreSQL tests")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_webhook_test" {
		t.Fatal("webhook integration tests require a loopback livento_webhook_test database")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := "tiktok_webhook_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	_, err = pool.Exec(ctx, `
  CREATE TABLE tenants (id UUID PRIMARY KEY);
  CREATE TABLE platform_connections (id UUID PRIMARY KEY, tenant_id UUID NOT NULL REFERENCES tenants(id), platform TEXT NOT NULL,
   external_account_id TEXT, account_name TEXT NOT NULL DEFAULT '', status TEXT DEFAULT 'active', metadata JSONB DEFAULT '{}'::jsonb,
   access_token TEXT, refresh_token TEXT, access_token_ciphertext BYTEA, refresh_token_ciphertext BYTEA,
   credential_key_id TEXT, credential_version INTEGER DEFAULT 1, token_expires_at TIMESTAMPTZ, refresh_expires_at TIMESTAMPTZ, created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
   UNIQUE(tenant_id, id), UNIQUE(tenant_id,platform,external_account_id));
  CREATE TABLE stream_sessions (id UUID PRIMARY KEY DEFAULT gen_random_uuid(), tenant_id UUID NOT NULL, platform_connection_id UUID, status TEXT NOT NULL);
  CREATE FUNCTION set_updated_at() RETURNS TRIGGER LANGUAGE plpgsql AS $$ BEGIN NEW.updated_at = CURRENT_TIMESTAMP; RETURN NEW; END $$;`)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"000006_tiktok_oauth_webhooks.up.sql", "000033_platform_webhook_durable_processing.up.sql", "000035_platform_oauth_one_time_states.up.sql", "000036_tiktok_publication_ledger.up.sql", "000037_tiktok_publication_webhooks.up.sql", "000038_tiktok_publication_reconciliation.up.sql", "000039_tiktok_shop_seller_grants.up.sql", "000057_tenant_profile_audit.up.sql"} {
		sql, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	return &postgresPlatformRepo{db: pool}
}

func TestPostgresTikTokWebhookRecoversExpiredLeaseAndBacksOff(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	now := time.Now().UTC().Truncate(time.Second)
	event := domain.WebhookEventRecord{Platform: domain.PlatformTikTok, DedupeKey: "recovery", EventType: "authorization.removed", Payload: map[string]any{"content": `{"reason":1}`}}
	first, err := repo.ClaimWebhookEvent(t.Context(), event, now, now.Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if item, err := repo.ClaimNextTikTokWebhook(t.Context(), now.Add(time.Second), now.Add(31*time.Second), 12); err != nil || item != nil {
		t.Fatalf("live lease claimed: item=%v err=%v", item, err)
	}
	second, err := repo.ClaimNextTikTokWebhook(t.Context(), now.Add(31*time.Second), now.Add(61*time.Second), 12)
	if err != nil || second == nil || second.Claim.Attempt != 2 || second.Claim.ClaimToken == first.ClaimToken {
		t.Fatalf("expired claim=%+v err=%v", second, err)
	}
	if second.Event.Payload["content"] != event.Payload["content"] {
		t.Fatal("persisted content changed")
	}
	if err := repo.MarkWebhookEventProcessed(t.Context(), first.EventID, first.ClaimToken, now); !errors.Is(err, domain.ErrWebhookProcessingClaimLost) {
		t.Fatalf("stale claim error=%v", err)
	}
	failedAt := now.Add(31 * time.Second)
	if err := repo.MarkWebhookEventFailed(t.Context(), second.Claim.EventID, second.Claim.ClaimToken, "retry", failedAt); err != nil {
		t.Fatal(err)
	}
	var next time.Time
	if err := repo.db.QueryRow(t.Context(), "SELECT next_attempt_at FROM platform_webhook_events WHERE id=$1", first.EventID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if !next.Equal(failedAt.Add(10 * time.Second)) {
		t.Fatalf("backoff=%v want 10s", next.Sub(failedAt))
	}
	if item, err := repo.ClaimNextTikTokWebhook(t.Context(), next.Add(-time.Second), next.Add(30*time.Second), 12); err != nil || item != nil {
		t.Fatalf("early retry=%v err=%v", item, err)
	}
	// Two replicas racing for one due event must get exactly one claim.
	var wait sync.WaitGroup
	claims := make(chan *domain.WebhookReplayClaim, 2)
	failures := make(chan error, 2)
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			item, err := repo.ClaimNextTikTokWebhook(t.Context(), next, next.Add(30*time.Second), 12)
			claims <- item
			failures <- err
		}()
	}
	wait.Wait()
	close(claims)
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	var winner *domain.WebhookReplayClaim
	for item := range claims {
		if item != nil {
			if winner != nil {
				t.Fatal("two replicas claimed one event")
			}
			winner = item
		}
	}
	if winner == nil {
		t.Fatal("due event not claimed")
	}
	if err := repo.MarkWebhookEventProcessed(t.Context(), winner.Claim.EventID, winner.Claim.ClaimToken, next); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimWebhookEvent(t.Context(), event, next, next.Add(time.Minute)); !errors.Is(err, domain.ErrWebhookDuplicate) {
		t.Fatalf("processed event replayed: %v", err)
	}
}

func TestPostgresTikTokWebhookAttemptLimitRetainsEvent(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	now := time.Now().UTC()
	event := domain.WebhookEventRecord{Platform: domain.PlatformTikTok, DedupeKey: "limit", EventType: "test"}
	claim, err := repo.ClaimWebhookEvent(t.Context(), event, now, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkWebhookEventFailed(t.Context(), claim.EventID, claim.ClaimToken, "failure", now); err != nil {
		t.Fatal(err)
	}
	if item, err := repo.ClaimNextTikTokWebhook(t.Context(), now.Add(time.Hour), now.Add(2*time.Hour), 1); err != nil || item != nil {
		t.Fatalf("exhausted retry=%v err=%v", item, err)
	}
	var status string
	if err := repo.db.QueryRow(t.Context(), "SELECT processing_status FROM platform_webhook_events WHERE id=$1", claim.EventID).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("retained status=%s err=%v", status, err)
	}
}

func TestPostgresTikTokOrderUpdateIsScopedAndRefundCannotRegress(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection, orderID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := repo.db.Exec(t.Context(), "INSERT INTO tenants(id) VALUES($1)", tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.db.Exec(t.Context(), "INSERT INTO platform_connections(id, tenant_id, platform) VALUES($1,$2,'tiktok')", connection, tenant); err != nil {
		t.Fatal(err)
	}
	order := &domain.TradeOrder{ID: orderID, TenantID: tenant, ConnectionID: connection, Platform: domain.PlatformTikTok, InternalOrderID: "internal", TradeOrderID: "trade", Status: domain.OrderStatusPending, IsSandbox: true}
	if err := repo.CreateTradeOrder(t.Context(), order); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*domain.TradeOrder){
		func(o *domain.TradeOrder) { o.TenantID = uuid.NewString() },
		func(o *domain.TradeOrder) { o.ConnectionID = uuid.NewString() },
		func(o *domain.TradeOrder) { o.InternalOrderID = "other" },
		func(o *domain.TradeOrder) { o.TradeOrderID = "other" },
		func(o *domain.TradeOrder) { o.IsSandbox = false },
	} {
		copy := *order
		mutate(&copy)
		if _, err := repo.UpdateTikTokTradeOrder(t.Context(), &copy, domain.OrderStatusSuccess, nil, nil); !errors.Is(err, domain.ErrOrderNotFound) {
			t.Fatalf("mismatch accepted: %v", err)
		}
	}
	refunded, err := repo.UpdateTikTokTradeOrder(t.Context(), order, domain.OrderStatusRefunded, nil, map[string]any{"refund_amount": 80})
	if err != nil || refunded.Status != domain.OrderStatusRefunded || refunded.FulfilledAt != nil {
		t.Fatalf("refund=%+v err=%v", refunded, err)
	}
	paidAt := time.Now().UTC()
	for _, status := range []string{domain.OrderStatusSuccess, domain.OrderStatusPartialRefund} {
		result, err := repo.UpdateTikTokTradeOrder(t.Context(), order, status, &paidAt, nil)
		if err != nil || result.Status != domain.OrderStatusRefunded {
			t.Fatalf("late event regressed refund=%+v err=%v", result, err)
		}
	}
	event := domain.WebhookEventRecord{Platform: domain.PlatformTikTok, DedupeKey: "owner", EventType: "minis.trade_order.redeem.success"}
	claim, err := repo.ClaimWebhookEvent(t.Context(), event, paidAt, paidAt.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.BindWebhookEventOwner(t.Context(), *claim, domain.WebhookEventOwnership{TenantID: tenant, PlatformConnectionID: connection}); err != nil {
		t.Fatal(err)
	}
	activity, err := repo.GetTikTokWebhookActivity(t.Context(), tenant, connection)
	if err != nil || activity.ReceivedCount != 1 || activity.ProcessingCount != 1 || activity.LastReceivedAt == nil {
		t.Fatalf("activity=%+v err=%v", activity, err)
	}
	for _, ids := range [][2]string{{uuid.NewString(), connection}, {tenant, uuid.NewString()}} {
		other, err := repo.GetTikTokWebhookActivity(t.Context(), ids[0], ids[1])
		if err != nil || other.ReceivedCount != 0 || other.LastReceivedAt != nil {
			t.Fatalf("activity crossed tenant/connection: %+v err=%v", other, err)
		}
	}
	if err := repo.BindWebhookEventOwner(t.Context(), *claim, domain.WebhookEventOwnership{TenantID: uuid.NewString(), PlatformConnectionID: connection}); !errors.Is(err, domain.ErrWebhookProcessingClaimLost) {
		t.Fatalf("event owner overwritten: %v", err)
	}
}

func TestPostgresTikTokRevocationPreservesNewGrantAndOtherPlatforms(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	// idx_platform_connections_external makes (tenant, platform, external id) unique, so one open id
	// can hold a tiktok row in several tenants (and a tiktok_shop row beside it), never two in one tenant.
	// A re-grant in the SAME tenant updates its row, which the other tenant's newer grant stands in for here.
	oldTenant, newTenant := uuid.NewString(), uuid.NewString()
	for _, tenant := range []string{oldTenant, newTenant} {
		if _, err := repo.db.Exec(t.Context(), "INSERT INTO tenants(id) VALUES($1)", tenant); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	for _, item := range []struct {
		account, platform, tenant string
		grant                     int64
	}{
		{"old", "tiktok", oldTenant, now.Add(-time.Minute).Unix()},
		{"new", "tiktok", newTenant, now.Add(time.Minute).Unix()},
		{"shop", "tiktok_shop", oldTenant, now.Add(-time.Minute).Unix()},
	} {
		_, err := repo.db.Exec(t.Context(), `INSERT INTO platform_connections(id,tenant_id,platform,external_account_id,metadata,access_token) VALUES($1,$2,$3,'same-open-id',jsonb_build_object('authorization_granted_at_unix',$4::bigint,'test_account',$5::text),'fixture-token')`, uuid.NewString(), item.tenant, item.platform, item.grant, item.account)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.RevokeTikTokAuthorization(t.Context(), "same-open-id", now); err != nil {
		t.Fatal(err)
	}
	rows, err := repo.db.Query(t.Context(), "SELECT metadata->>'test_account', status, COALESCE(access_token,'') FROM platform_connections")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var account, status, token string
		if err := rows.Scan(&account, &status, &token); err != nil {
			t.Fatal(err)
		}
		if account == "old" {
			if status != "disconnected" || token != "" {
				t.Fatal("revoked grant kept credentials")
			}
		} else if status != "active" || token == "" {
			t.Fatalf("unrelated/newer grant changed: %s", account)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresTikTokRefreshCannotReviveRevokedConnectionOrOverwriteNewerTokens(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	ring, err := credential.NewKeyring("test", base64.StdEncoding.EncodeToString(make([]byte, 32)), "")
	if err != nil {
		t.Fatal(err)
	}
	repo.keyring = ring
	tenant, connection := uuid.NewString(), uuid.NewString()
	if _, err := repo.db.Exec(t.Context(), "INSERT INTO tenants(id) VALUES($1)", tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.db.Exec(t.Context(), `INSERT INTO platform_connections(id,tenant_id,platform,external_account_id,access_token,refresh_token,metadata) VALUES($1,$2,'tiktok','open','old-access','old-refresh','{"scopes":["user.info.basic","video.publish"],"authorization_granted_at_unix":1}')`, connection, tenant); err != nil {
		t.Fatal(err)
	}
	snapshot, err := repo.GetConnectionTokens(t.Context(), tenant, connection)
	if err != nil || snapshot.Scope != "user.info.basic video.publish" || snapshot.Revision == "" {
		t.Fatalf("snapshot=%+v err=%v", snapshot, err)
	}
	stale := *snapshot
	snapshot.AccessToken, snapshot.RefreshToken, snapshot.Scope = "new-access", "new-refresh", "user.info.basic"
	if err := repo.UpdateConnectionTokens(t.Context(), connection, snapshot, domain.ConnectionStatusActive); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateConnectionTokens(t.Context(), connection, &stale, domain.ConnectionStatusActive); !errors.Is(err, domain.ErrConnectionNotFound) {
		t.Fatalf("stale write accepted: %v", err)
	}
	refreshed, err := repo.GetConnectionTokens(t.Context(), tenant, connection)
	if err != nil || refreshed.AccessToken != "new-access" || refreshed.Scope != "user.info.basic" {
		t.Fatalf("rotation/scopes not persisted: %+v err=%v", refreshed, err)
	}
	if err := repo.RevokeTikTokAuthorization(t.Context(), "open", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateConnectionTokens(t.Context(), connection, refreshed, domain.ConnectionStatusActive); !errors.Is(err, domain.ErrConnectionNotFound) {
		t.Fatalf("revoked connection revived: %v", err)
	}
	revoked, err := repo.GetConnectionTokens(t.Context(), tenant, connection)
	if err != nil || revoked.Status != domain.ConnectionStatusDisconnected || revoked.AccessToken != "" || revoked.RefreshToken != "" {
		t.Fatalf("revoked credential remained: %+v err=%v", revoked, err)
	}
}
