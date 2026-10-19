package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type explainedQuery struct {
	sql  string
	args []any
}

type scaleCaptureTx struct {
	pgx.Tx
	queries []explainedQuery
}

func (tx *scaleCaptureTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.queries = append(tx.queries, explainedQuery{sql, args})
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func (tx *scaleCaptureTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.queries = append(tx.queries, explainedQuery{sql, args})
	return tx.Tx.Query(ctx, sql, args...)
}

// Rollback-only synthetic history. Executes actual repository SQL as the
// restricted reader and captures all eight revenue queries plus the funnel.
func TestBusinessPostgresScale(t *testing.T) {
	_, db := testPGRepo(t)
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	namespace, tenant, plan := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash,created_at)
 SELECT md5($1||i::text)::uuid,md5($1||i::text)||'@invalid.test','PRIVATE_HASH',
 '2000-01-01'::timestamptz+(i%730)*interval '1 day' FROM generate_series(1,100000) i`, namespace)
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES ($1::uuid,'PRIVATE_SCALE',$1::text,md5($2||'1')::uuid)`, tenant, namespace)
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES ($1::uuid,'scale_'||$1::text,'Scale',2000,2000,1)`, plan)
	exec(`INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at)
 SELECT $2::uuid,md5($1||i::text)::uuid,$3::uuid,'momo',md5($1||i::text||':'||j::text),md5($1||i::text||':'||j::text),2000,
 CASE WHEN j%5=0 THEN 'pending' ELSE 'paid' END,
 '2000-01-01'::timestamptz+(i%730+j*30)*interval '1 day',
 '2000-01-01'::timestamptz+(i%730+j*30)*interval '1 day',
 CASE WHEN j%5=0 THEN NULL ELSE '2000-01-01'::timestamptz+(i%730+j*30)*interval '1 day'+interval '1 hour' END
 FROM generate_series(1,100000) i CROSS JOIN generate_series(1,10) j`, namespace, tenant, plan)
	for _, table := range []string{"users", "payment_orders", "service_plans", "customer_contact_profiles"} {
		exec("ANALYZE public." + table)
	}
	exec(`ALTER TABLE payment_orders FORCE ROW LEVEL SECURITY`)
	exec(`SET LOCAL ROLE platform_admin_test_reader`)
	q := businessQuery{From: time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2002, 1, 1, 0, 0, 0, 0, time.UTC), Bucket: "day", Limit: 100}
	capture := &scaleCaptureTx{Tx: tx}
	start := time.Now()
	if _, err := adminRevenue(ctx, capture, q); err != nil {
		t.Fatal(err)
	}
	revenueTime := time.Since(start)
	start = time.Now()
	if _, err := readSignupPayment(ctx, capture, q); err != nil {
		t.Fatal(err)
	}
	funnelTime := time.Since(start)
	t.Logf("SCALE users=100000 payment_orders=1000000 window_days=365 reader=restricted revenue_queries=8 revenue_ms=%.3f funnel_ms=%.3f", float64(revenueTime.Microseconds())/1000, float64(funnelTime.Microseconds())/1000)
	for i, query := range capture.queries {
		var raw []byte
		if err := tx.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query.sql, query.args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var compact any
		if err := json.Unmarshal(raw, &compact); err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(compact)
		t.Logf("EXPLAIN query=%d sql=%s plan=%s", i+1, query.sql, encoded)
	}
	// Reserve one second of the existing five-second HTTP budget for audit and
	// gateway work. Slow local evidence fails acceptance instead of hiding risk.
	if revenueTime >= 4*time.Second || funnelTime >= 4*time.Second {
		t.Fatalf("business reads exceed 4s scale budget: revenue=%v funnel=%v", revenueTime, funnelTime)
	}
}
