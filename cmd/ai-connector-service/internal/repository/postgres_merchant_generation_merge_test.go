package repository

import (
	"context"
	"testing"
)

// Compare-and-set of the merchant generation record against a real PostgreSQL
// (same LIVENTO_019_TEST_* databases as the terminal suite).
func TestMergeMerchantGenerationIfIsCompareAndSet(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	tenant, session := s.TenantID, s.BusinessSessionID
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := admin.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	batch := func() *string {
		var b *string
		if err := admin.QueryRow(ctx, `SELECT state #>> '{merchant_generation,batch_id}' FROM session_script_preparation WHERE tenant_id=$1 AND session_id=$2`, tenant, session).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	put := func(set, prev, next string) bool {
		t.Helper()
		ok, err := repo.MergeMerchantGenerationIf(ctx, tenant, session, set, prev, next)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	if put("set-A", "", "b1") {
		t.Fatal("no stored preparation: must not write")
	}
	exec(`INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, '{"merchant_preparation":{"script_set_id":"set-A"}}'::jsonb) ON CONFLICT (tenant_id, session_id) DO UPDATE SET state = session_script_preparation.state || EXCLUDED.state`, tenant, session)
	if put("set-B", "", "b1") {
		t.Fatal("another set than the stored preparation must not write")
	}
	if !put("set-A", "", "b1") || batch() == nil || *batch() != "b1" {
		t.Fatal("first write with empty predecessor must succeed")
	}
	if put("set-A", "", "b2") || *batch() != "b1" {
		t.Fatal("stale predecessor must not overwrite")
	}
	if !put("set-A", "b1", "b2") || *batch() != "b2" {
		t.Fatal("matching predecessor must write")
	}
	// preparation replaced by set B: a record of set A counts as "no batch" for B
	exec(`INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, '{"merchant_preparation":{"script_set_id":"set-B"}}'::jsonb) ON CONFLICT (tenant_id, session_id) DO UPDATE SET state = session_script_preparation.state || EXCLUDED.state`, tenant, session)
	if put("set-A", "b2", "b3") {
		t.Fatal("a Start that began with the old set must not write")
	}
	if !put("set-B", "", "b9") || *batch() != "b9" {
		t.Fatal("new set starts from an empty predecessor")
	}
}
