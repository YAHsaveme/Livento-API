package repository

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAuthoringBudgetsAtomicAndScoped(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	if _, err := admin.Exec(ctx, `INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, '{"merchant_preparation":{"script_set_id":"set-A"}}'::jsonb) ON CONFLICT (tenant_id, session_id) DO UPDATE SET state = session_script_preparation.state || EXCLUDED.state`, s.TenantID, s.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	race := func(run func(int) (bool, error), want int32) {
		t.Helper()
		var wg sync.WaitGroup
		var accepted atomic.Int32
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				ok, err := run(i)
				if err != nil {
					t.Error(err)
				}
				if ok {
					accepted.Add(1)
				}
			}(i)
		}
		wg.Wait()
		if accepted.Load() != want {
			t.Fatalf("accepted %d want %d", accepted.Load(), want)
		}
	}
	race(func(i int) (bool, error) {
		return repo.ReserveMerchantGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", "", fmt.Sprint("full-", i), 3, 360, []string{"empty-product"}, false)
	}, 3)
	race(func(i int) (bool, error) {
		return repo.ReserveMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", fmt.Sprint("part-", i), 10)
	}, 10)
	var fullKey, partKey string
	if err := admin.QueryRow(ctx, `SELECT state #>> '{merchant_generation_budget,request_key}', (SELECT key FROM jsonb_object_keys(state #> '{merchant_part_generation_budget,keys}') AS key LIMIT 1) FROM session_script_preparation WHERE tenant_id=$1 AND session_id=$2`, s.TenantID, s.BusinessSessionID).Scan(&fullKey, &partKey); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.ReserveMerchantGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", "", fullKey, 3, 420, []string{"different-product"}, true); err != nil || !ok {
		t.Fatal("full replay lost")
	}
	var target int
	var productID string
	var replace bool
	if err := admin.QueryRow(ctx, `SELECT
		(state #>> '{merchant_generation_budget,target_seconds}')::int,
		state #>> '{merchant_generation_budget,product_ids,0}',
		(state #>> '{merchant_generation_budget,replace_existing}')::boolean
		FROM session_script_preparation WHERE tenant_id=$1 AND session_id=$2`,
		s.TenantID, s.BusinessSessionID).Scan(&target, &productID, &replace); err != nil || target != 360 || productID != "empty-product" || replace {
		t.Fatalf("replay changed reserved request: target=%d product=%q replace=%t err=%v", target, productID, replace, err)
	}
	if ok, err := repo.ReserveMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", partKey, 10); err != nil || !ok {
		t.Fatal("part replay lost")
	}
	if ok, _ := repo.ReserveMerchantPartGeneration(ctx, "other-tenant", s.BusinessSessionID, "set-A", partKey, 10); ok {
		t.Fatal("cross-tenant quota reached")
	}
	if _, err := admin.Exec(ctx, `INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, '{"merchant_preparation":{"script_set_id":"set-B"}}'::jsonb) ON CONFLICT (tenant_id, session_id) DO UPDATE SET state = session_script_preparation.state || EXCLUDED.state`, s.TenantID, s.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := repo.ReserveMerchantGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-B", "", "new-set", 3, 360, []string{"product"}, true); ok {
		t.Fatal("new set reset full budget")
	}
	if ok, _ := repo.ReserveMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-B", "new-part", 10); ok {
		t.Fatal("new set reset part budget")
	}
}

func TestPartRefundAtomicIdempotentAndBounded(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	if _, err := admin.Exec(ctx, `INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, '{"merchant_preparation":{"script_set_id":"set-A"}}'::jsonb) ON CONFLICT (tenant_id, session_id) DO UPDATE SET state = session_script_preparation.state || EXCLUDED.state`, s.TenantID, s.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.ReserveMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", "k1", 10); err != nil || !ok {
		t.Fatal("reserve")
	}
	if err := repo.BindMerchantPartWorkflow(ctx, s.TenantID, s.BusinessSessionID, "wf1", "k1"); err != nil {
		t.Fatal(err)
	}
	var refunded atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, err := repo.RefundMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "k1"); err != nil {
				t.Error(err)
			} else if ok {
				refunded.Add(1)
			}
		}()
	}
	wg.Wait()
	if refunded.Load() != 1 {
		t.Fatalf("refunded %d times", refunded.Load())
	}
	if ok, _ := repo.RefundMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "never-reserved"); ok {
		t.Fatal("refunded an unknown key")
	}
	var used, failed int
	var wf string
	if err := admin.QueryRow(ctx, `SELECT (state #>> '{merchant_part_generation_budget,used}')::int,(state #>> '{merchant_part_generation_budget,failed}')::int,state #>> '{merchant_part_generation_budget,workflows,wf1}' FROM session_script_preparation WHERE tenant_id=$1 AND session_id=$2`, s.TenantID, s.BusinessSessionID).Scan(&used, &failed, &wf); err != nil || used != 0 || failed != 1 || wf != "k1" {
		t.Fatalf("used=%d failed=%d wf=%q err=%v", used, failed, wf, err)
	}
	if ok, err := repo.ReserveMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", "k1", 10); err != nil || !ok {
		t.Fatal("replay")
	}
	if err := admin.QueryRow(ctx, `SELECT (state #>> '{merchant_part_generation_budget,used}')::int FROM session_script_preparation WHERE tenant_id=$1 AND session_id=$2`, s.TenantID, s.BusinessSessionID).Scan(&used); err != nil || used != 0 {
		t.Fatalf("replay re-charged: %d", used)
	}
}

func TestPartReserveKeepsRefundBookkeeping(t *testing.T) {
	repo, admin, _ := ownerSessionsRepo(t)
	ctx := context.Background()
	s := seedTerminalSession(t, admin)
	if _, err := admin.Exec(ctx, `INSERT INTO session_script_preparation (tenant_id, session_id, state) VALUES ($1, $2, '{"merchant_preparation":{"script_set_id":"set-A"}}'::jsonb) ON CONFLICT (tenant_id, session_id) DO UPDATE SET state = session_script_preparation.state || EXCLUDED.state`, s.TenantID, s.BusinessSessionID); err != nil {
		t.Fatal(err)
	}
	reserve := func(key string) {
		t.Helper()
		if ok, err := repo.ReserveMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "set-A", key, 10); err != nil || !ok {
			t.Fatalf("reserve %s: %v", key, err)
		}
	}
	state := func() (used, failed int, wf1, wf2 string, refunded bool) {
		t.Helper()
		if err := admin.QueryRow(ctx, `SELECT (state #>> '{merchant_part_generation_budget,used}')::int,
 COALESCE((state #>> '{merchant_part_generation_budget,failed}')::int,0),
 COALESCE(state #>> '{merchant_part_generation_budget,workflows,wf1}',''),
 COALESCE(state #>> '{merchant_part_generation_budget,workflows,wf2}',''),
 COALESCE(state #> '{merchant_part_generation_budget,refunded}' ? 'k1',false)
 FROM session_script_preparation WHERE tenant_id=$1 AND session_id=$2`, s.TenantID, s.BusinessSessionID).Scan(&used, &failed, &wf1, &wf2, &refunded); err != nil {
			t.Fatal(err)
		}
		return
	}
	reserve("k1")
	if err := repo.BindMerchantPartWorkflow(ctx, s.TenantID, s.BusinessSessionID, "wf1", "k1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.RefundMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "k1"); err != nil || !ok {
		t.Fatal("refund")
	}
	reserve("k2") // a different key must not wipe failed/refunded/workflows
	if err := repo.BindMerchantPartWorkflow(ctx, s.TenantID, s.BusinessSessionID, "wf2", "k2"); err != nil {
		t.Fatal(err)
	}
	if used, failed, wf1, wf2, refunded := state(); used != 1 || failed != 1 || wf1 != "k1" || wf2 != "k2" || !refunded {
		t.Fatalf("bookkeeping lost: used=%d failed=%d wf1=%q wf2=%q refunded=%v", used, failed, wf1, wf2, refunded)
	}
	reserve("k1") // clicking the old key again: no charge, no second refund
	if ok, _ := repo.RefundMerchantPartGeneration(ctx, s.TenantID, s.BusinessSessionID, "k1"); ok {
		t.Fatal("old key refunded twice")
	}
	if used, failed, _, _, _ := state(); used != 1 || failed != 1 {
		t.Fatalf("old key replay changed budget: used=%d failed=%d", used, failed)
	}
}
