package repository

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// session_script_preparation (migration 000117) against a real, disposable PostgreSQL with the full migration chain
// (scripts/test-script-preparation-postgres.sh), on the same LIVENTO_019_TEST_* databases as the terminal suite:
//
//	LIVENTO_019_TEST_DATABASE_URL        superuser, used ONLY to seed and to inspect
//	LIVENTO_019_TEST_OWNER_DATABASE_URL  NOSUPERUSER NOBYPASSRLS, OWNER of ai_runtime_sessions and the new table (the
//	                                     service role: RLS is ENABLE, not FORCE, so it reads without a tenant GUC)
//	LIVENTO_019_TEST_APP_DATABASE_URL    NOSUPERUSER NOBYPASSRLS, not the owner, granted on the new table only

func scriptPrepSeed(t *testing.T, admin *pgxpool.Pool, s terminalFixtureSession, state string) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), `
		INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, $3::jsonb)
		ON CONFLICT (tenant_id, session_id) DO UPDATE SET state = EXCLUDED.state`,
		s.TenantID, s.BusinessSessionID, state); err != nil {
		t.Fatal(err)
	}
}

func scriptPrepLegacy(t *testing.T, admin *pgxpool.Pool, s terminalFixtureSession, metadata string) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), `UPDATE ai_runtime_sessions SET metadata = metadata || $3::jsonb WHERE tenant_id = $1 AND stream_session_id = $2`,
		s.TenantID, s.BusinessSessionID, metadata); err != nil {
		t.Fatal(err)
	}
}

func scriptPrepState(t *testing.T, repo *postgresAIRuntimeControlRepository, s terminalFixtureSession) (map[string]any, bool) {
	t.Helper()
	state, found, err := repo.GetScriptPreparation(context.Background(), s.TenantID, s.BusinessSessionID)
	if err != nil {
		t.Fatal(err)
	}
	return state, found
}

func scriptPrepUsed(t *testing.T, admin *pgxpool.Pool, s terminalFixtureSession, path string) int {
	t.Helper()
	var used int
	if err := admin.QueryRow(context.Background(), `SELECT COALESCE((state #>> $3::text[])::int, 0) FROM session_script_preparation WHERE tenant_id = $1 AND session_id = $2`,
		s.TenantID, s.BusinessSessionID, []string{path, "used"}).Scan(&used); err != nil {
		t.Fatal(err)
	}
	return used
}

// scriptPrepRace runs call from 20 goroutines and returns how many were accepted.
func scriptPrepRace(t *testing.T, call func(i int) (bool, error)) int32 {
	t.Helper()
	var wg sync.WaitGroup
	var accepted atomic.Int32
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ok, err := call(i)
			if err != nil {
				t.Error(err)
			}
			if ok {
				accepted.Add(1)
			}
		}(i)
	}
	wg.Wait()
	return accepted.Load()
}

func TestScriptPreparationPostgresMergeIsAnUpsertThatReplacesTopLevelKeys(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	for _, patch := range []map[string]any{{"a": 1, "b": 2}, {"a": 3}} {
		if err := repo.MergeScriptPreparation(ctx, s.TenantID, s.BusinessSessionID, patch); err != nil {
			t.Fatal(err)
		}
	}
	state, _ := scriptPrepState(t, repo, s)
	if want := map[string]any{"a": float64(3), "b": float64(2)}; !reflect.DeepEqual(state, want) {
		t.Fatalf("state = %#v", state)
	}
}

func TestScriptPreparationPostgresMergeWorksWithoutARuntimeRow(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	if _, err := admin.Exec(context.Background(), `DELETE FROM ai_runtime_sessions WHERE tenant_id = $1 AND stream_session_id = $2`, s.TenantID, s.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if err := repo.MergeScriptPreparation(context.Background(), s.TenantID, s.BusinessSessionID, map[string]any{"a": 1}); err != nil {
		t.Fatalf("the store must not depend on the runtime row: %v", err)
	}
}

func TestScriptPreparationPostgresMergeForAnUnknownSessionIsNotFound(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	err := repo.MergeScriptPreparation(context.Background(), s.TenantID, uuid.NewString(), map[string]any{"a": 1})
	if !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestScriptPreparationPostgresMergeForAnotherTenantsSessionIsNotFound(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	mine, theirs := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
	err := repo.MergeScriptPreparation(context.Background(), mine.TenantID, theirs.BusinessSessionID, map[string]any{"a": 1})
	if !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestScriptPreparationPostgresGetIsScopedByTenant(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	mine, theirs := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, mine, `{"a":1}`)
	_, found, err := repo.GetScriptPreparation(context.Background(), theirs.TenantID, mine.BusinessSessionID)
	if err != nil || found {
		t.Fatalf("found = %v, err = %v", found, err)
	}
}

func TestScriptPreparationPostgresGetWithoutARowIsNotFound(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	if _, found := scriptPrepState(t, repo, s); found {
		t.Fatal("a session without a row must report found=false")
	}
}

func TestScriptPreparationPostgresConcurrentGenerationReservationsAcceptExactlyTheLimit(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, s, `{"merchant_preparation":{"script_set_id":"set-A"}}`)
	accepted := scriptPrepRace(t, func(i int) (bool, error) {
		return repo.ReserveMerchantGeneration(context.Background(), s.TenantID, s.BusinessSessionID, "set-A", "", fmt.Sprint("full-", i), 3, 360, []string{"product"}, true)
	})
	if accepted != 3 {
		t.Fatalf("accepted %d, want 3", accepted)
	}
}

func TestScriptPreparationPostgresConcurrentPartReservationsAcceptExactlyTheLimit(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, s, `{"merchant_preparation":{"script_set_id":"set-A"}}`)
	accepted := scriptPrepRace(t, func(i int) (bool, error) {
		return repo.ReserveMerchantPartGeneration(context.Background(), s.TenantID, s.BusinessSessionID, "set-A", fmt.Sprint("part-", i), 10)
	})
	if accepted != 10 {
		t.Fatalf("accepted %d, want 10", accepted)
	}
}

func TestScriptPreparationPostgresGenerationReplayOfTheSameRequestKeyDoesNotSpendAgain(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, s, `{"merchant_preparation":{"script_set_id":"set-A"}}`)
	for i := 0; i < 3; i++ {
		if ok, err := repo.ReserveMerchantGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", "", "same-key", 3, 360, []string{"product"}, true); err != nil || !ok {
			t.Fatalf("attempt %d: ok=%v err=%v", i, ok, err)
		}
	}
	if used := scriptPrepUsed(t, admin, s, "merchant_generation_budget"); used != 1 {
		t.Fatalf("used = %d, want 1", used)
	}
}

func TestScriptPreparationPostgresPartReplayOfTheSameKeyDoesNotSpendAgain(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, s, `{"merchant_preparation":{"script_set_id":"set-A"}}`)
	for i := 0; i < 3; i++ {
		if ok, err := repo.ReserveMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", "same-part", 10); err != nil || !ok {
			t.Fatalf("attempt %d: ok=%v err=%v", i, ok, err)
		}
	}
	if used := scriptPrepUsed(t, admin, s, "merchant_part_generation_budget"); used != 1 {
		t.Fatalf("used = %d, want 1", used)
	}
}

func TestScriptPreparationPostgresAnotherTenantCannotReserveOnMySession(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	mine, theirs := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, mine, `{"merchant_preparation":{"script_set_id":"set-A"}}`)
	ok, _ := repo.ReserveMerchantGeneration(context.Background(), theirs.TenantID, mine.BusinessSessionID, "set-A", "", "k", 3, 360, []string{"product"}, true)
	if ok {
		t.Fatal("a reservation crossed tenants")
	}
}

func TestScriptPreparationPostgresAnotherTenantCannotMoveMyGenerationRecord(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	mine, theirs := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, mine, `{"merchant_preparation":{"script_set_id":"set-A"}}`)
	ok, _ := repo.MergeMerchantGenerationIf(context.Background(), theirs.TenantID, mine.BusinessSessionID, "set-A", "", "b1")
	if ok {
		t.Fatal("a compare-and-set crossed tenants")
	}
}

func TestScriptPreparationPostgresReserveWithoutARowIsRejected(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	ok, err := repo.ReserveMerchantGeneration(context.Background(), s.TenantID, s.BusinessSessionID, "set-A", "", "k", 3, 360, []string{"product"}, true)
	if err != nil || ok {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
}

func TestScriptPreparationPostgresAdoptCopiesOnlyTheFourScriptKeys(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	scriptPrepLegacy(t, admin, s, `{"merchant_preparation":{"script_set_id":"set-A"},"merchant_generation_budget":{"used":2},"merchant_binding":{"script_set_id":"set-A"}}`)
	if adopted, err := repo.AdoptLegacyScriptPreparation(context.Background(), s.TenantID, s.BusinessSessionID); err != nil || !adopted {
		t.Fatalf("adopted = %v, err = %v", adopted, err)
	}
	state, _ := scriptPrepState(t, repo, s)
	want := map[string]any{"merchant_preparation": map[string]any{"script_set_id": "set-A"}, "merchant_generation_budget": map[string]any{"used": float64(2)}}
	if !reflect.DeepEqual(state, want) {
		t.Fatalf("state = %#v", state)
	}
}

func TestScriptPreparationPostgresAdoptedBudgetKeepsCountingFromTheLegacyUsage(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	scriptPrepLegacy(t, admin, s, `{"merchant_preparation":{"script_set_id":"set-A"},"merchant_generation_budget":{"request_key":"old","used":3,"target_seconds":360}}`)
	if _, err := repo.AdoptLegacyScriptPreparation(ctx, s.TenantID, s.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := repo.ReserveMerchantGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", "", "new", 3, 360, []string{"product"}, true); ok {
		t.Fatal("a session that spent its budget before the migration got a fresh one")
	}
}

func TestScriptPreparationPostgresAdoptNeverOverwritesAnExistingRow(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, s, `{"merchant_preparation":{"script_set_id":"new-set"}}`)
	scriptPrepLegacy(t, admin, s, `{"merchant_preparation":{"script_set_id":"legacy-set"}}`)
	adopted, err := repo.AdoptLegacyScriptPreparation(context.Background(), s.TenantID, s.BusinessSessionID)
	if err != nil || adopted {
		t.Fatalf("adopted = %v, err = %v", adopted, err)
	}
	state, _ := scriptPrepState(t, repo, s)
	if want := map[string]any{"merchant_preparation": map[string]any{"script_set_id": "new-set"}}; !reflect.DeepEqual(state, want) {
		t.Fatalf("state = %#v", state)
	}
}

func TestScriptPreparationPostgresAdoptWithoutLegacyKeysCreatesNoRow(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	adopted, err := repo.AdoptLegacyScriptPreparation(context.Background(), s.TenantID, s.BusinessSessionID)
	if _, found := scriptPrepState(t, repo, s); err != nil || adopted || found {
		t.Fatalf("adopted = %v, found = %v, err = %v", adopted, found, err)
	}
}

func TestScriptPreparationPostgresAdoptLeavesTheRuntimeMetadataUntouched(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	scriptPrepLegacy(t, admin, s, `{"merchant_preparation":{"script_set_id":"set-A"}}`)
	read := func() string {
		var metadata string
		if err := admin.QueryRow(context.Background(), `SELECT metadata::text FROM ai_runtime_sessions WHERE tenant_id = $1 AND stream_session_id = $2`, s.TenantID, s.BusinessSessionID).Scan(&metadata); err != nil {
			t.Fatal(err)
		}
		return metadata
	}
	before := read()
	if _, err := repo.AdoptLegacyScriptPreparation(context.Background(), s.TenantID, s.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if after := read(); after != before {
		t.Fatalf("metadata changed:\n%s\n%s", before, after)
	}
}

func TestScriptPreparationPostgresAdoptIsScopedByTenant(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	mine, theirs := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
	scriptPrepLegacy(t, admin, mine, `{"merchant_preparation":{"script_set_id":"set-A"}}`)
	adopted, err := repo.AdoptLegacyScriptPreparation(context.Background(), theirs.TenantID, mine.BusinessSessionID)
	if err != nil || adopted {
		t.Fatalf("adopted = %v, err = %v", adopted, err)
	}
}

func TestScriptPreparationPostgresConcurrentAdoptsCreateExactlyOneRow(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	scriptPrepLegacy(t, admin, s, `{"merchant_preparation":{"script_set_id":"set-A"}}`)
	accepted := scriptPrepRace(t, func(int) (bool, error) {
		return repo.AdoptLegacyScriptPreparation(context.Background(), s.TenantID, s.BusinessSessionID)
	})
	if accepted != 1 {
		t.Fatalf("adopted %d times, want 1", accepted)
	}
}

// --- row level security, as a restricted non-owner role -------------------------------------------------------------

// scriptPrepApp is a NOSUPERUSER NOBYPASSRLS role that does not own the table, so every statement is subject to the policy.
func scriptPrepApp(t *testing.T) *pgxpool.Pool {
	t.Helper()
	app := terminalPool(t, "LIVENTO_019_TEST_APP_DATABASE_URL", 4)
	requireUnprivileged(t, app)
	var owns bool
	if err := app.QueryRow(context.Background(), `SELECT pg_get_userbyid(relowner) = current_user FROM pg_class WHERE oid = 'public.session_script_preparation'::regclass`).Scan(&owns); err != nil || owns {
		t.Fatalf("the app role must not own the table (owns=%v err=%v): RLS would be bypassed", owns, err)
	}
	return app
}

// scriptPrepAppTx opens a transaction as the app role with app.current_tenant set ("" leaves it unset).
func scriptPrepAppTx(t *testing.T, app *pgxpool.Pool, tenant string) pgx.Tx {
	t.Helper()
	tx, err := app.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if tenant != "" {
		if _, err := tx.Exec(context.Background(), `SELECT set_config('app.current_tenant', $1, true)`, tenant); err != nil {
			t.Fatal(err)
		}
	}
	return tx
}

func TestScriptPreparationPostgresRowLevelSecurityShowsARestrictedRoleOnlyItsOwnTenant(t *testing.T) {
	_, admin, _ := ownerSessionsRepo(t)
	app := scriptPrepApp(t)
	mine, theirs := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, mine, `{"a":1}`)
	scriptPrepSeed(t, admin, theirs, `{"a":2}`)
	var rows int
	if err := scriptPrepAppTx(t, app, mine.TenantID).QueryRow(context.Background(), `SELECT count(*) FROM session_script_preparation`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("rows = %d, err = %v", rows, err)
	}
}

func TestScriptPreparationPostgresRowLevelSecurityHidesEverythingWithoutATenant(t *testing.T) {
	_, admin, _ := ownerSessionsRepo(t)
	app := scriptPrepApp(t)
	scriptPrepSeed(t, admin, seedTerminalSession(t, admin), `{"a":1}`)
	var rows int
	if err := scriptPrepAppTx(t, app, "").QueryRow(context.Background(), `SELECT count(*) FROM session_script_preparation`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows = %d, err = %v", rows, err)
	}
}

func TestScriptPreparationPostgresRowLevelSecurityRejectsAWriteForAnotherTenant(t *testing.T) {
	_, admin, _ := ownerSessionsRepo(t)
	app := scriptPrepApp(t)
	mine, theirs := seedTerminalSession(t, admin), seedTerminalSession(t, admin)
	_, err := scriptPrepAppTx(t, app, mine.TenantID).Exec(context.Background(),
		`INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, '{}')`, theirs.TenantID, theirs.BusinessSessionID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("err = %v, want an RLS violation (42501)", err)
	}
}

func TestScriptPreparationPostgresRowLevelSecurityLetsARestrictedRoleWriteItsOwnTenant(t *testing.T) {
	_, admin, _ := ownerSessionsRepo(t)
	app := scriptPrepApp(t)
	mine := seedTerminalSession(t, admin)
	tag, err := scriptPrepAppTx(t, app, mine.TenantID).Exec(context.Background(),
		`INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, '{"a":1}')`, mine.TenantID, mine.BusinessSessionID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rows = %d, err = %v", tag.RowsAffected(), err)
	}
}

func TestScriptPreparationPostgresNothingIsOpenToPublic(t *testing.T) {
	_, admin, _ := ownerSessionsRepo(t)
	var open bool
	if err := admin.QueryRow(context.Background(), `SELECT has_table_privilege('public', 'session_script_preparation', 'SELECT')`).Scan(&open); err != nil || open {
		t.Fatalf("open = %v, err = %v", open, err)
	}
}

func TestScriptPreparationPostgresStateMustBeAJSONObject(t *testing.T) {
	_, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	_, err := admin.Exec(context.Background(), `INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, '[]')`, s.TenantID, s.BusinessSessionID)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("err = %v, want a CHECK violation (23514)", err)
	}
}

func TestScriptPreparationPostgresDeletingTheStreamSessionDeletesItsRow(t *testing.T) {
	_, admin, _ := ownerSessionsRepo(t)
	s := seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, s, `{"a":1}`)
	if _, err := admin.Exec(context.Background(), `DELETE FROM stream_sessions WHERE tenant_id = $1 AND id = $2`, s.TenantID, s.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM session_script_preparation WHERE tenant_id = $1 AND session_id = $2`, s.TenantID, s.BusinessSessionID).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows = %d, err = %v", rows, err)
	}
}

func TestScriptPreparationPostgresUpdatedAtMovesOnMerge(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	scriptPrepSeed(t, admin, s, `{"a":1}`)
	if _, err := admin.Exec(ctx, `UPDATE session_script_preparation SET updated_at = updated_at - interval '1 hour' WHERE tenant_id = $1 AND session_id = $2`, s.TenantID, s.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if err := repo.MergeScriptPreparation(ctx, s.TenantID, s.BusinessSessionID, map[string]any{"b": 2}); err != nil {
		t.Fatal(err)
	}
	var moved bool
	if err := admin.QueryRow(ctx, `SELECT updated_at > now() - interval '1 minute' FROM session_script_preparation WHERE tenant_id = $1 AND session_id = $2`, s.TenantID, s.BusinessSessionID).Scan(&moved); err != nil || !moved {
		t.Fatalf("moved = %v, err = %v", moved, err)
	}
}
