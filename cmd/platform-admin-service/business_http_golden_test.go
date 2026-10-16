package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBusinessPostgresHTTPGoldens(t *testing.T) {
	repo, db := testPGRepo(t)
	ctx := context.Background()
	// Separate namespace from the retained survey fixtures (71000000...).
	const user = "74000000-0000-4000-8000-000000000001"
	const tenant = "74000000-0000-4000-8000-000000000002"
	const plan = "74000000-0000-4000-8000-000000000003"
	execSQL(t, db, `INSERT INTO users(id,email,password_hash,created_at) VALUES ($1,'business-golden@invalid.test','PRIVATE_HASH','1995-01-01')`, user)
	t.Cleanup(func() {
		for _, query := range []string{
			`DELETE FROM payment_orders WHERE user_id=$1`,
			`DELETE FROM tenant_members WHERE user_id=$1`,
			`DELETE FROM tenants WHERE created_by=$1`,
			`DELETE FROM users WHERE id=$1`,
		} {
			if _, err := db.Exec(ctx, query, user); err != nil {
				t.Error(err)
			}
		}
		execSQL(t, db, `DELETE FROM service_plans WHERE id=$1`, plan)
		var remaining int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM users WHERE id=$1`, user).Scan(&remaining); err != nil || remaining != 0 {
			t.Errorf("fixture user not removed: count=%d err=%v", remaining, err)
		}
	})
	execSQL(t, db, `INSERT INTO tenants(id,name,slug,created_by,created_at) VALUES ($1,'PRIVATE_WORKSPACE','business-golden',$2,'1995-01-01')`, tenant, user)
	execSQL(t, db, `INSERT INTO tenant_members(tenant_id,user_id,role,joined_at) VALUES ($1,$2,'owner','1995-01-01')`, tenant, user)
	execSQL(t, db, `INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES ($1,'business_golden','Golden',2000,2000,1)`, plan)
	execSQL(t, db, `INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at) VALUES ($1,$2,$3,'momo','business-golden','business-golden',2000,'paid','1995-01-03','1995-01-01','1995-01-02')`, tenant, user, plan)
	now := time.Date(1995, 3, 2, 0, 0, 0, 0, time.UTC)
	cfg := testConfig()
	h := newHandler(cfg, repo, func() time.Time { return now })
	for _, route := range []string{"overview", "revenue"} {
		t.Run(route, func(t *testing.T) {
			w := request(h, "GET", adminPrefix+route+"?from=1995-01-01T00:00:00Z&to=1995-03-02T00:00:00Z", adminToken(t, cfg))
			if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
			}
			assertA4NoCredentials(t, json.RawMessage(w.Body.Bytes()))
			if bytes.Contains(w.Body.Bytes(), []byte("PRIVATE_")) || bytes.Contains(w.Body.Bytes(), []byte("@invalid.test")) {
				t.Fatal("aggregate response exposed fixture identity/secret")
			}
			var normalized bytes.Buffer
			if err := json.Indent(&normalized, w.Body.Bytes(), "", "  "); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("..", "..", "docs", "testdata", "platform-admin-"+route+".golden.json")
			if os.Getenv("LIVENTO_028_UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, normalized.Bytes(), 0644); err != nil {
					t.Fatal(err)
				}
			}
			expected, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(bytes.TrimSpace(expected), bytes.TrimSpace(normalized.Bytes())) {
				t.Fatalf("real %s HTTP response differs from golden: %v", route, err)
			}
		})
	}
}
