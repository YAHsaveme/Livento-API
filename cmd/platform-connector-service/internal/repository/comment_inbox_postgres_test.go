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
