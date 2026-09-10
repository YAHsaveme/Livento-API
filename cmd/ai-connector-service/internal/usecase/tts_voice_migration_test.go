package usecase

import (
	"strings"
	"testing"
)

func TestTTSVoiceProfileMigrationIsTenantSafeAndDoesNotPersistReferenceAudio(t *testing.T) {
	sql := readRootMigrationFile(t, "000030_ai_tts_voice_profiles.up.sql")
	for _, required := range []string{
		"CREATE TABLE ai_tts_voice_profiles",
		"tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE",
		"UNIQUE (tenant_id, idempotency_key)",
		"UNIQUE (tenant_id, id)",
		"ALTER TABLE ai_tts_voice_profiles ENABLE ROW LEVEL SECURITY",
		"CREATE POLICY ai_tts_voice_profiles_tenant_isolation",
		"status IN ('provisioning', 'active', 'failed', 'deleted')",
	} {
		if !strings.Contains(sql, required) {
			t.Fatalf("TTS voice migration missing %q", required)
		}
	}
	table := sql[strings.Index(sql, "CREATE TABLE ai_tts_voice_profiles"):]
	table = table[:strings.Index(table, ");")+2]
	for _, forbidden := range []string{"reference_wav", "reference_audio", "speaker_embedding", "provider_payload", "api_key"} {
		if strings.Contains(strings.ToLower(table), forbidden) {
			t.Fatalf("TTS voice mapping must not persist %q", forbidden)
		}
	}
}

func TestTTSVoiceReconciliationMigrationUsesLeaseAndOperatorSafeStates(t *testing.T) {
	sql := readRootMigrationFile(t, "000031_ai_tts_voice_profile_reconciliation.up.sql")
	for _, required := range []string{
		"CREATE TABLE ai_tts_voice_profile_operations",
		"UNIQUE (tenant_id, profile_id, operation_type)",
		"state IN ('pending', 'leased', 'retry_wait', 'operator_review', 'completed', 'failed')",
		"lease_token UUID",
		"lease_expires_at TIMESTAMP WITH TIME ZONE",
		"legacy_outcome_unknown",
		"legacy_preset_retry",
		"ALTER TABLE ai_tts_voice_profile_operations ENABLE ROW LEVEL SECURITY",
		"WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)",
	} {
		if !strings.Contains(sql, required) {
			t.Fatalf("TTS voice reconciliation migration missing %q", required)
		}
	}
	table := sql[strings.Index(sql, "CREATE TABLE ai_tts_voice_profile_operations"):]
	table = table[:strings.Index(table, ");")+2]
	for _, forbidden := range []string{"reference_wav", "reference_audio", "speaker_embedding", "provider_payload", "api_key"} {
		if strings.Contains(strings.ToLower(table), forbidden) {
			t.Fatalf("TTS voice operation must not persist %q", forbidden)
		}
	}
}
