package repository

import (
	"github.com/livento/livento/pkg/testsource"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebhookProcessingMigrationKeepsInboxRetrySafeAndTenantScoped(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..", "..", "..")
	migrationPath := filepath.Join(repositoryRoot, "migrations", "000033_platform_webhook_durable_processing.up.sql")
	content, err := os.ReadFile(migrationPath)
	if err != nil {
		t.Fatalf("read webhook migration: %v", err)
	}
	migration := string(content)
	for _, required := range []string{
		"tenant_id UUID",
		"platform_connection_id UUID",
		"provider_subscription_id VARCHAR(255)",
		"processing_status VARCHAR(20) NOT NULL DEFAULT 'pending'",
		"processing_claim_token UUID",
		"processing_lease_until TIMESTAMP WITH TIME ZONE",
		"processing_status IN ('pending', 'processing', 'processed', 'failed')",
		"platform_webhook_events_processing_claim_check",
		"platform_webhook_events_processed_check",
		"DROP POLICY IF EXISTS platform_webhook_events_tenant_bypass",
		"platform_webhook_events_tenant_isolation",
	} {
		if !strings.Contains(migration, required) {
			t.Errorf("webhook migration is missing %q", required)
		}
	}
	if strings.Contains(migration, "CREATE POLICY platform_webhook_events_tenant_bypass") {
		t.Fatal("up migration must not restore the legacy USING (true) webhook policy")
	}
}

func TestWebhookProcessingSourceClaimsBeforeSideEffectsAndCompletesAfterward(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..", "..", "..")
	repositorySource, err := testsource.ReadGroup(filepath.Join(
		repositoryRoot,
		"cmd", "platform-connector-service", "internal", "repository", "postgres.go",
	))
	if err != nil {
		t.Fatalf("read webhook repository: %v", err)
	}
	for _, required := range []string{
		"ClaimWebhookEvent(",
		"FOR UPDATE",
		"processing_attempts = processing_attempts + 1",
		"platform_webhook_events.tenant_id, EXCLUDED.tenant_id",
		"MarkWebhookEventProcessed(",
		"MarkWebhookEventFailed(",
	} {
		if !strings.Contains(string(repositorySource), required) {
			t.Errorf("webhook repository is missing %q", required)
		}
	}

	processorSource, err := os.ReadFile(filepath.Join(
		repositoryRoot,
		"cmd", "platform-connector-service", "internal", "usecase", "webhook_processor.go",
	))
	if err != nil {
		t.Fatalf("read webhook processor: %v", err)
	}
	for _, required := range []string{
		"ResolveWebhookEventOwnership(",
		"ClaimWebhookEvent(",
		"context.WithoutCancel(ctx)",
		"MarkWebhookEventFailed(",
		"MarkWebhookEventProcessed(",
		"ProviderSubscriptionID:",
	} {
		if !strings.Contains(string(processorSource), required) {
			t.Errorf("webhook processor is missing %q", required)
		}
	}
}
