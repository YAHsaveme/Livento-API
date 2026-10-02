package repository

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestCanonicalCommentDedupeKeyUsesTenantSessionAccountAndExternalMessage(t *testing.T) {
	base := domain.NormalizedChatMessage{
		TenantID:          "tenant-1",
		SessionID:         "session-1",
		Platform:          "youtube",
		PlatformAccountID: "channel-1",
		PlatformMessageID: "comment-1",
		NormalizedText:    "Giá bao nhiêu?",
		ReceivedAt:        time.Date(2026, time.September, 24, 2, 0, 0, 0, time.UTC),
	}

	first := canonicalCommentDedupeKey(base)
	if first != canonicalCommentDedupeKey(base) || len(first) != 64 {
		t.Fatalf("dedupe key is not deterministic SHA-256: %q", first)
	}
	changed := base
	changed.PlatformAccountID = "channel-2"
	if first == canonicalCommentDedupeKey(changed) {
		t.Fatal("dedupe key did not isolate platform accounts")
	}
	changed = base
	changed.TenantID = "tenant-2"
	if first == canonicalCommentDedupeKey(changed) {
		t.Fatal("dedupe key did not isolate tenants")
	}
}

func TestCanonicalCommentContentHashRejectsTimestampIdentityDrift(t *testing.T) {
	base := domain.NormalizedChatMessage{
		TenantID: "tenant-1", SessionID: "session-1", Platform: domain.PlatformFacebook,
		PlatformAccountID: "page-1", PlatformMessageID: "comment-1", NormalizedText: "Giá bao nhiêu?",
		ReceivedAt: time.Date(2026, time.September, 24, 2, 0, 0, 0, time.UTC),
	}
	changed := base
	changed.ReceivedAt = changed.ReceivedAt.Add(time.Second)
	if canonicalCommentContentHash(base) == canonicalCommentContentHash(changed) {
		t.Fatal("provider timestamp drift reused the same canonical content hash")
	}
}

func TestCanonicalCommentContentHashIgnoresClockDerivedTimestampForNonFacebook(t *testing.T) {
	for _, platform := range []string{domain.PlatformTwitch, "youtube"} {
		first := domain.NormalizedChatMessage{
			TenantID: "tenant-1", SessionID: "session-1", Platform: platform,
			PlatformAccountID: "acct-1", PlatformMessageID: "msg-1", NormalizedText: "hello",
			ReceivedAt: time.Date(2026, time.October, 2, 1, 0, 0, 0, time.UTC),
		}
		redelivered := first
		redelivered.ReceivedAt = first.ReceivedAt.Add(37 * time.Second)
		if canonicalCommentContentHash(first) != canonicalCommentContentHash(redelivered) {
			t.Fatalf("%s redelivery with a different processing-clock timestamp changed the content hash", platform)
		}
	}
}

func TestCommentInboxMigrationEnforcesDurabilityAndTenantBinding(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "migrations", "000028_platform_comment_inbox.up.sql")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	sql := string(raw)
	required := []string{
		"CREATE TABLE platform_comment_inbox",
		"FOREIGN KEY (tenant_id, session_id)",
		"REFERENCES stream_sessions (tenant_id, id)",
		"FOREIGN KEY (tenant_id, platform_connection_id)",
		"UNIQUE (tenant_id, session_id, platform, external_account_id, external_message_id)",
		"UNIQUE (tenant_id, canonical_dedupe_key)",
		"publish_claim_token UUID",
		"ALTER TABLE platform_comment_inbox ENABLE ROW LEVEL SECURITY",
		"WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)",
	}
	for _, fragment := range required {
		if !strings.Contains(sql, fragment) {
			t.Errorf("migration missing %q", fragment)
		}
	}
}

func TestCommentPublishBatchQueryIsBoundedTenantScopedAndSkipLocked(t *testing.T) {
	required := []string{
		"publish_attempts < $2",
		"LIMIT $1",
		"FOR UPDATE SKIP LOCKED",
		"inbox.tenant_id = candidates.tenant_id",
		"publish_claim_token = gen_random_uuid()",
		"publish_lease_until <= CURRENT_TIMESTAMP",
		"RETURNING inbox.tenant_id, inbox.publish_claim_token",
	}
	for _, fragment := range required {
		if !strings.Contains(commentClaimPublishBatchSQL, fragment) {
			t.Errorf("claim batch query missing %q", fragment)
		}
	}
}

func TestClaimPublishBatchRejectsUnboundedInputs(t *testing.T) {
	repository := &postgresCommentInboxRepository{}
	if _, err := repository.ClaimPublishBatch(t.Context(), 0, 10, time.Now(), time.Now()); err == nil {
		t.Fatal("ClaimPublishBatch() batch size error = nil")
	}
	if _, err := repository.ClaimPublishBatch(t.Context(), 10, 0, time.Now(), time.Now()); err == nil {
		t.Fatal("ClaimPublishBatch() max attempts error = nil")
	}
}

func TestFacebookFencedInboxWriteChecksActiveLeaseAndCompleteBinding(t *testing.T) {
	path := "comment_inbox_postgres.go"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read repository: %v", err)
	}
	source := string(raw)
	for _, fragment := range []string{
		"StoreFacebookCanonical",
		"ensureFacebookCommentFence",
		"binding.lease_token = $2",
		"binding.lease_until > CURRENT_TIMESTAMP",
		"session.platform_connection_id = binding.platform_connection_id",
		"session.platform_account_id = binding.external_account_id",
		"btrim(COALESCE(session.external_session_id, '')) = binding.external_live_id",
		"connection.status = $10",
		"FOR KEY SHARE OF binding, session, connection",
	} {
		if !strings.Contains(source, fragment) {
			t.Errorf("fenced inbox write missing %q", fragment)
		}
	}
}

func TestFacebookFenceRejectsEveryBindingIdentityMismatch(t *testing.T) {
	fence := domain.FacebookCommentIntakeFence{
		BindingID: "binding-1", ClaimToken: "claim-1", TenantID: "tenant-1", SessionID: "session-1",
		PlatformConnectionID: "connection-1", ExternalAccountID: "page-1", ExternalLiveID: "live-1",
	}
	message := domain.NormalizedChatMessage{
		TenantID: "tenant-1", SessionID: "session-1", Platform: domain.PlatformFacebook,
		PlatformConnectionID: "connection-1", PlatformAccountID: "page-1",
		Metadata: map[string]any{"facebook_live_video_id": "live-1"},
	}
	if !facebookFenceMatchesMessage(fence, message) {
		t.Fatal("matching Facebook binding was rejected")
	}
	for name, mutate := range map[string]func(*domain.NormalizedChatMessage){
		"wrong tenant":     func(value *domain.NormalizedChatMessage) { value.TenantID = "tenant-2" },
		"wrong session":    func(value *domain.NormalizedChatMessage) { value.SessionID = "session-2" },
		"wrong Page":       func(value *domain.NormalizedChatMessage) { value.PlatformAccountID = "page-2" },
		"wrong connection": func(value *domain.NormalizedChatMessage) { value.PlatformConnectionID = "connection-2" },
		"wrong Live":       func(value *domain.NormalizedChatMessage) { value.Metadata["facebook_live_video_id"] = "live-2" },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := message
			candidate.Metadata = map[string]any{"facebook_live_video_id": "live-1"}
			mutate(&candidate)
			if facebookFenceMatchesMessage(fence, candidate) {
				t.Fatalf("%s was accepted", name)
			}
		})
	}
}
