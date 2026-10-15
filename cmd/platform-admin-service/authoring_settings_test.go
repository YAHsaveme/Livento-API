package main

import (
	"context"
	"github.com/livento/livento/pkg/authoringpolicy"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type settingsStub struct {
	stubRepository
	policy authoringpolicy.Policy
	writes int
}

func (s *settingsStub) AuthoringPolicy(context.Context) (authoringpolicy.Policy, error) {
	return s.policy, nil
}
func (s *settingsStub) UpdateAuthoringPolicy(_ context.Context, p authoringpolicy.Policy, _ string) (authoringpolicy.Policy, error) {
	if p.Version != s.policy.Version {
		return p, errSettingsConflict
	}
	p.Version++
	s.policy = p
	s.writes++
	return p, nil
}
func TestAuthoringSettingsAuthorityAndCAS(t *testing.T) {
	cfg := testConfig()
	repo := &settingsStub{policy: authoringpolicy.Default()}
	h := newHandler(cfg, repo, time.Now)
	call := func(token, body string) int {
		req := httptest.NewRequest(http.MethodPut, adminPrefix+"authoring-settings", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	body := `{"version":1,"target_seconds":420,"full_runs":4,"part_runs":12}`
	if call(merchantToken(t, cfg, "admin"), body) != 403 || repo.writes != 0 {
		t.Fatal("merchant reached settings write")
	}
	token := adminToken(t, cfg)
	if call(token, body) != 200 || repo.writes != 1 {
		t.Fatal("operator update failed")
	}
	if call(token, body) != 409 || repo.writes != 1 {
		t.Fatal("stale config overwrote newer values")
	}
	if call(token, `{"version":2,"target_seconds":420,"full_runs":0,"part_runs":12}`) != 400 || repo.writes != 1 {
		t.Fatal("invalid budget accepted")
	}
	repo.auditErr = context.Canceled
	if call(token, `{"version":2,"target_seconds":420,"full_runs":4,"part_runs":12}`) != 503 || repo.writes != 1 {
		t.Fatal("write without audit")
	}
}

func TestAuthoringSettingsPostgres(t *testing.T) {
	admin := testPool(t, "LIVENTO_028_TEST_DATABASE_URL")
	settings := testPool(t, "LIVENTO_028_TEST_SETTINGS_DATABASE_URL")
	repo := &pgRepository{settings: settings}
	ctx := context.Background()
	if err := validateSettingsRole(ctx, settings); err != nil {
		t.Fatal(err)
	}
	old, err := repo.AuthoringPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := old
	next.TargetSeconds = 420
	saved, err := repo.UpdateAuthoringPolicy(ctx, next, operatorSubject)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Version != old.Version+1 {
		t.Fatal("no version fence")
	}
	if _, err := repo.UpdateAuthoringPolicy(ctx, next, operatorSubject); err != errSettingsConflict {
		t.Fatal("CAS lost")
	}
	var count int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM platform_authoring_policy_history WHERE version=$1 AND updated_by=$2`, saved.Version, operatorSubject).Scan(&count); err != nil || count != 1 {
		t.Fatal("missing config history")
	}
	if _, err := settings.Exec(ctx, `UPDATE products SET name='unauthorized'`); err == nil {
		t.Fatal("settings role reached merchant products")
	}
	if _, err := settings.Exec(ctx, `DELETE FROM platform_authoring_policy_history`); err == nil {
		t.Fatal("settings role erased audit history")
	}
	var login string
	if err := settings.QueryRow(ctx, `SELECT current_user`).Scan(&login); err != nil {
		t.Fatal(err)
	}
	// A non-inherited membership can still permit SET ROLE, even though all
	// direct table privilege checks look safe.
	if _, err := admin.Exec(ctx, `CREATE ROLE authoring_hidden_merchant NOLOGIN`); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, `DROP ROLE authoring_hidden_merchant`)
	grant := `GRANT authoring_hidden_merchant TO ` + login + ` WITH INHERIT FALSE, SET TRUE`
	if _, err := admin.Exec(ctx, grant); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, `REVOKE authoring_hidden_merchant FROM `+login)
	if err := validateSettingsRole(ctx, settings); err == nil {
		t.Fatal("hidden SET ROLE membership accepted")
	}
}
