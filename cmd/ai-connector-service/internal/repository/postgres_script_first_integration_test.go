package repository

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// Script-first authoring against real PostgreSQL (scripts/test-script-preparation-postgres.sh): a stream that is still
// draft/scheduled has no ai_runtime_sessions row, yet its script is composed, budgeted and read. The names start with
// TestScriptPreparationPostgres so the script's required-proof list and -run filter pick them up.

// seedStreamWithoutRuntime adds a second stream with the given status to the tenant of s: no runtime row, no avatar.
func seedStreamWithoutRuntime(t *testing.T, admin *pgxpool.Pool, s terminalFixtureSession, status string) terminalFixtureSession {
	t.Helper()
	id := uuid.NewString()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform_account_id, status, scheduled_start_at, scheduled_end_at, catalog_preparation_mode)
		SELECT $1, tenant_id, ai_host_id, ai_host_config_id, 'script-first', 'account-1', $3, now(), now() + interval '2 hours', 'merchant_preparation_required'
		FROM stream_sessions WHERE tenant_id = $4 AND id = $2`, id, s.BusinessSessionID, status, s.TenantID); err != nil {
		t.Fatal(err)
	}
	draft := s
	draft.BusinessSessionID = id
	return draft
}

func scriptFirstState() map[string]any {
	return map[string]any{
		"merchant_preparation":       map[string]any{"script_set_id": "set-1"},
		"merchant_facts_fingerprint": map[string]any{"stable": "sha256:abc", "facts_version": "sha256:def"},
	}
}

func TestScriptPreparationPostgresStreamStatusIsReadableAtEveryBusinessStatus(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	for _, status := range []string{"draft", "scheduled", "preparing", "ended"} {
		t.Run(status, func(t *testing.T) {
			stream := seedStreamWithoutRuntime(t, admin, s, status)
			got, err := repo.GetStreamStatus(context.Background(), stream.TenantID, stream.BusinessSessionID)
			if err != nil || got != status {
				t.Fatalf("status = %q, err = %v", got, err)
			}
		})
	}
}

func TestScriptPreparationPostgresStreamStatusOfAnotherTenantIsNotFound(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	mine, theirs := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
	if _, err := repo.GetStreamStatus(context.Background(), mine.TenantID, theirs.BusinessSessionID); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestScriptPreparationPostgresStreamStatusOfAnUnknownStreamIsNotFound(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	if _, err := repo.GetStreamStatus(context.Background(), s.TenantID, uuid.NewString()); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestScriptPreparationPostgresDraftStreamHasNoRuntimeRowYetItsScriptIsStored(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	draft := seedStreamWithoutRuntime(t, admin, seedTerminalSession(t, admin), "draft")
	if _, err := repo.GetRuntimeSession(ctx, draft.TenantID, draft.BusinessSessionID); !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("a draft stream must have no runtime row: %v", err)
	}
	if err := repo.MergeScriptPreparation(ctx, draft.TenantID, draft.BusinessSessionID, scriptFirstState()); err != nil {
		t.Fatalf("authoring at draft must not need the runtime row: %v", err)
	}
}

func TestScriptPreparationPostgresScriptAuthoredAtDraftIsReadAfterTheAvatarStarts(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	draft := seedStreamWithoutRuntime(t, admin, seedTerminalSession(t, admin), "draft")
	if err := repo.MergeScriptPreparation(ctx, draft.TenantID, draft.BusinessSessionID, scriptFirstState()); err != nil {
		t.Fatal(err)
	}
	startRuntimeAfterDraft(t, repo, draft)
	state, found := scriptPrepState(t, repo, draft)
	want := map[string]any{
		"merchant_preparation":       map[string]any{"script_set_id": "set-1"},
		"merchant_facts_fingerprint": map[string]any{"stable": "sha256:abc", "facts_version": "sha256:def"},
	}
	if !found || !reflect.DeepEqual(state, want) {
		t.Fatalf("found = %v, state = %#v", found, state)
	}
}

func TestScriptPreparationPostgresStartingTheAvatarCopiesNoScriptKeysIntoTheRuntimeRow(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	draft := seedStreamWithoutRuntime(t, admin, seedTerminalSession(t, admin), "draft")
	if err := repo.MergeScriptPreparation(ctx, draft.TenantID, draft.BusinessSessionID, scriptFirstState()); err != nil {
		t.Fatal(err)
	}
	startRuntimeAfterDraft(t, repo, draft)
	var leaked bool
	if err := admin.QueryRow(ctx, `SELECT metadata ?| $3::text[] FROM ai_runtime_sessions WHERE tenant_id = $1 AND stream_session_id = $2`,
		draft.TenantID, draft.BusinessSessionID, legacyScriptPreparationKeys).Scan(&leaked); err != nil || leaked {
		t.Fatalf("script keys in the runtime row = %v, err = %v", leaked, err)
	}
}

func TestScriptPreparationPostgresAdoptAfterTheAvatarStartsKeepsTheScriptAuthoredAtDraft(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	draft := seedStreamWithoutRuntime(t, admin, seedTerminalSession(t, admin), "draft")
	if err := repo.MergeScriptPreparation(ctx, draft.TenantID, draft.BusinessSessionID, scriptFirstState()); err != nil {
		t.Fatal(err)
	}
	startRuntimeAfterDraft(t, repo, draft)
	adopted, err := repo.AdoptLegacyScriptPreparation(ctx, draft.TenantID, draft.BusinessSessionID)
	if err != nil || adopted {
		t.Fatalf("adopted = %v, err = %v", adopted, err)
	}
}

func TestScriptPreparationPostgresGenerationBudgetIsReservedOnADraftStreamWithoutARuntimeRow(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	draft := seedStreamWithoutRuntime(t, admin, seedTerminalSession(t, admin), "draft")
	if err := repo.MergeScriptPreparation(ctx, draft.TenantID, draft.BusinessSessionID, scriptFirstState()); err != nil {
		t.Fatal(err)
	}
	reserved, err := repo.ReserveMerchantGeneration(ctx, draft.TenantID, draft.BusinessSessionID, "set-1", "", "mg-1", 3, 360, []string{"product"}, true)
	if err != nil || !reserved {
		t.Fatalf("reserved = %v, err = %v", reserved, err)
	}
}

func TestScriptPreparationPostgresGenerationRecordIsMovedOnADraftStreamWithoutARuntimeRow(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	draft := seedStreamWithoutRuntime(t, admin, seedTerminalSession(t, admin), "draft")
	if err := repo.MergeScriptPreparation(ctx, draft.TenantID, draft.BusinessSessionID, scriptFirstState()); err != nil {
		t.Fatal(err)
	}
	written, err := repo.MergeMerchantGenerationIf(ctx, draft.TenantID, draft.BusinessSessionID, "set-1", "", "batch-1")
	if err != nil || !written {
		t.Fatalf("written = %v, err = %v", written, err)
	}
}

func TestScriptPreparationPostgresARecreatedScriptReplacesThePointerAndItsFingerprintTogether(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	draft := seedStreamWithoutRuntime(t, admin, seedTerminalSession(t, admin), "draft")
	if err := repo.MergeScriptPreparation(ctx, draft.TenantID, draft.BusinessSessionID, scriptFirstState()); err != nil {
		t.Fatal(err)
	}
	recreated := map[string]any{
		"merchant_preparation":       map[string]any{"script_set_id": "set-2"},
		"merchant_facts_fingerprint": map[string]any{"stable": "sha256:new", "facts_version": "sha256:newer"},
	}
	if err := repo.MergeScriptPreparation(ctx, draft.TenantID, draft.BusinessSessionID, recreated); err != nil {
		t.Fatal(err)
	}
	state, _ := scriptPrepState(t, repo, draft)
	if !reflect.DeepEqual(state, recreated) {
		t.Fatalf("state = %#v", state)
	}
}

func TestScriptPreparationPostgresOtherTenantsDraftScriptIsInvisible(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	mine := seedStreamWithoutRuntime(t, admin, seedTerminalSession(t, admin), "draft")
	theirs := seedTerminalSession(t, admin)
	if err := repo.MergeScriptPreparation(ctx, mine.TenantID, mine.BusinessSessionID, scriptFirstState()); err != nil {
		t.Fatal(err)
	}
	if _, found, err := repo.GetScriptPreparation(ctx, theirs.TenantID, mine.BusinessSessionID); err != nil || found {
		t.Fatalf("found = %v, err = %v", found, err)
	}
}

// startRuntimeAfterDraft is what the prepare event does once the stream moved to preparing: claim the runtime row,
// then complete the start. It must not disturb the script authored before.
func startRuntimeAfterDraft(t *testing.T, repo *postgresAIRuntimeControlRepository, draft terminalFixtureSession) {
	t.Helper()
	ctx := context.Background()
	binding, err := repo.GetStreamBinding(ctx, draft.TenantID, draft.BusinessSessionID)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := repo.ClaimRuntimeSession(ctx, &domain.AIRuntimeSession{
		TenantID: draft.TenantID, StreamSessionID: draft.BusinessSessionID,
		AIHostID: binding.AIHostID, AIHostConfigID: binding.AIHostConfigID,
		IdempotencyKey: "stream-prepare:" + draft.BusinessSessionID, RequestHash: strings.Repeat("b", 64),
		Metadata: map[string]any{"is_sandbox": true}, CreatedBy: "stream-lifecycle",
	})
	if err != nil || !claim.Acquired {
		t.Fatalf("claim = %+v, err = %v", claim, err)
	}
	if _, err := repo.CompleteRuntimeSessionStart(ctx, draft.TenantID, draft.BusinessSessionID, domain.AIRuntimeSessionStartCompletion{
		RuntimeSessionID: "rt-" + draft.BusinessSessionID, Mode: "SANDBOX", LiveKitURL: "ws://livekit.test",
		MetadataPatch: map[string]any{"execution_contract": "p0.execution.v1", "execution_generation": claim.Session.ID},
		StartedAt:     time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}
