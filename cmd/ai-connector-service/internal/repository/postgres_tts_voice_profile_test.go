package repository

import (
	"github.com/livento/livento/pkg/testsource"
	"strings"
	"testing"
)

func TestTTSVoiceReconciliationSQLUsesLeaseAndNeverQueuesUnknownClone(t *testing.T) {
	contents, err := testsource.ReadGroup("postgres_tts_voice_profile.go")
	if err != nil {
		t.Fatalf("read repository source: %v", err)
	}
	source := string(contents)
	for _, required := range []string{
		"FOR UPDATE OF operation SKIP LOCKED",
		"lease_token = gen_random_uuid()",
		"profile.profile_kind = 'preset' OR operation.provider_profile_id IS NOT NULL",
		"profile.profile_kind = 'cloned'",
		"operation.provider_profile_id IS NULL",
		"state = 'operator_review'",
		"lease_expired_outcome_unknown",
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("TTS voice reconciliation repository missing %q", required)
		}
	}
}
