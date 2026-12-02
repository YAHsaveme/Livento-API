package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const financeProofWindow = "from=1981-11-29T17:00:00Z&to=1981-12-31T17:00:00Z"

func TestFinancePostgresReports(t *testing.T) {
	repo, db := testPGRepo(t)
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
	exec("SET LOCAL TIME ZONE 'UTC'")
	namespace := uuid.NewString()
	user, plan := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES ($1,$2,'TEST')`, user, "test-cx2-"+namespace+"@invalid.test")
	exec(`INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES ($1,$2,'TEST',100000,100000,1)`, plan, "test_cx2_"+namespace[:8])
	tenants := map[string]string{}
	for _, class := range []string{"customer", "internal", "test", "demo"} {
		id := uuid.NewString()
		tenants[class] = id
		exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES ($1,'TEST CX-2',$2,$3)`, id, "test-"+id, user)
		if class != "customer" {
			exec(`INSERT INTO finance_tenant_classifications(tenant_id,classification,reason,set_by) VALUES ($1,$2,'TEST private reason','TEST private operator')`, id, class)
		}
	}
	at := func(raw string) time.Time {
		t.Helper()
		value, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	monday := at("1981-11-29T17:00:00Z")
	december := at("1981-11-30T17:00:00Z")
	upper := at("1981-12-31T17:00:00Z")
	order := func(tenant, provider, status string, when time.Time) string {
		id := uuid.NewString()
		exec(`INSERT INTO payment_orders(id,tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at)
   VALUES ($1,$2,$3,$4,$5,$1::uuid::text,$1::uuid::text,100000,$6,$7::timestamptz+interval '1 day',$7)`, id, tenant, user, plan, provider, status, when)
		return id
	}
	settle := func(class string, when time.Time) (string, string) {
		tenant := tenants[class]
		id := order(tenant, "momo", "pending", when)
		movement := uuid.NewString()
		exec(`UPDATE payment_orders SET status='paid',paid_at=$2,settled_at=$2 WHERE id=$1`, id, when)
		exec(`INSERT INTO finance_money_movements(id,kind,order_id,tenant_id,amount_vnd,effective_at,effective_at_source,provenance,channel,beneficiary_match,source_event_provider,source_event_key,recorded_by,external_reference)
   VALUES ($1,'settlement',$2,$3,100000,$4,'provider_signed','momo_ipn','momo','mismatched','momo',$2::uuid::text,'TEST private operator',$5)`, movement, id, tenant, when, "TEST private reference "+id)
		return id, movement
	}
	settle("customer", monday.Add(-time.Second))
	original, originalMovement := settle("customer", monday)
	settle("customer", december)
	settle("customer", upper)
	for _, class := range []string{"internal", "test", "demo"} {
		settle(class, december)
	}
	refundAt := december.Add(24 * time.Hour)
	evidence, claim, refund := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO finance_evidence_documents(id,kind,media_type,byte_size,content,content_sha256,original_filename,uploaded_by,retention_until)
   VALUES ($1,'bank_statement','text/csv',4,convert_to('TEST','UTF8'),sha256(convert_to('TEST','UTF8')),'TEST.csv','TEST private operator',CURRENT_DATE+365)`, evidence)
	exec(`INSERT INTO finance_manual_claims(id,kind,order_id,tenant_id,amount_vnd,bank_effective_at,bank_reference,beneficiary_account_last4,evidence_document_id,proposed_by,proposed_session,idempotency_key,request_hash)
   VALUES ($1,'refund',$2,$3,25000,$4,'TEST private bank reference 1234','1234',$5,'TEST private operator',gen_random_uuid(),gen_random_uuid(),sha256(convert_to('TEST','UTF8')))`, claim, original, tenants["customer"], refundAt, evidence)
	exec(`INSERT INTO finance_money_movements(id,kind,order_id,tenant_id,amount_vnd,effective_at,effective_at_source,provenance,channel,beneficiary_match,claim_id,recorded_by,approved_by)
   VALUES ($1,'refund',$2,$3,25000,$4,'bank_statement','bank_statement_reconciliation','momo','matched',$5,'TEST maker','TEST checker')`, refund, original, tenants["customer"], refundAt, claim)
	exec(`UPDATE finance_manual_claims SET state='approved',decided_by='TEST checker',decided_session=gen_random_uuid(),decided_at=$2,decision_reason='TEST private reason',movement_id=$3 WHERE id=$1`, claim, refundAt, refund)
	exec(`INSERT INTO payment_receipts(kind,receipt_number,order_id,tenant_id,movement_id,snapshot,snapshot_sha256,created_at)
   VALUES ('payment_receipt','LVT-RC-1981-000001',$1,$2,$3,'{}',sha256(convert_to('{}','UTF8')),$4)`, original, tenants["customer"], originalMovement, december)
	exec(`INSERT INTO finance_review_items(kind,dedupe_key,tenant_id,observed_at,status,resolution,resolved_by,resolved_at)
  VALUES ('unknown_order',$1,NULL,$4,'open',NULL,NULL,NULL),
   ('beneficiary_mismatch',$2,$5,$4,'open',NULL,NULL,NULL),
   ('duplicate_payment',$3,$6,$4,'resolved','TEST private reason','TEST private operator',$4)`, namespace+"-1", namespace+"-2", namespace+"-3", december, tenants["internal"], tenants["customer"])
	for _, status := range []string{"pending", "failed", "cancelled", "expired"} {
		order(tenants["customer"], "payos", status, december)
	}
	order(tenants["customer"], "bank_transfer", "pending", december)
	exec("SET CONSTRAINTS ALL IMMEDIATE")
	// Run queries under the real restricted role while seeing the uncommitted
	// fixture. Rollback keeps immutable TEST facts out of other proof suites.
	var role string
	if err := tx.QueryRow(ctx, `SELECT 'platform_admin_read_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	exec("SET LOCAL ROLE " + pgx.Identifier{role}.Sanitize())

	queryFor := func(report, raw string) financeQuery {
		t.Helper()
		q, err := parseFinanceQuery(report, raw, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	cashFor := func(raw string) cashReport {
		t.Helper()
		out, err := readFinanceCash(ctx, tx, queryFor("cash", raw))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	cash := cashFor(financeProofWindow + "&bucket=month")
	if len(cash.Series) != 2 || cash.Series[0].Net != 100000 || cash.Series[1].Net != 75000 ||
		cash.Totals.Net != 175000 || cash.Totals.Payers != 1 || cash.Totals.Settlements != 2 || cash.Totals.RefundCount != 1 ||
		cash.Quality.Reviews != (cashReviews{1, 1}) || cash.Quality.Provenance["momo_ipn"] != 2 ||
		cash.Quality.Beneficiary["mismatched"] != 2 || cash.Quality.TimeSource["bank_statement"] != 1 {
		t.Fatalf("unexpected customer cash %+v", cash)
	}
	for _, class := range []string{"internal", "test", "demo"} {
		if cash.Excluded[class] != (cashAmounts{Gross: 100000, Settlements: 1}) {
			t.Fatalf("missing exclusion %s: %+v", class, cash.Excluded)
		}
	}
	all := cashFor(financeProofWindow + "&population=all&bucket=day")
	if all.Totals.Net != 475000 || all.Totals.Payers != 4 || all.Quality.Reviews != (cashReviews{2, 1}) ||
		len(all.Series) != 3 || all.Series[1].At.Format(time.RFC3339) != "1981-12-01T00:00:00+07:00" {
		t.Fatalf("unexpected all cash %+v", all)
	}
	weeks := cashFor(financeProofWindow + "&bucket=week")
	if len(weeks.Series) != 1 || weeks.Series[0].At.Format(time.RFC3339) != "1981-11-30T00:00:00+07:00" {
		t.Fatalf("bad weeks: %+v", weeks.Series)
	}
	refundOnly := cashFor("from=1981-12-01T17:00:00Z&to=1981-12-31T17:00:00Z")
	if refundOnly.Totals.Net != -25000 || refundOnly.Totals.RefundCount != 1 || refundOnly.Totals.Settlements != 0 {
		t.Fatal("refund excluded from its effective period")
	}

	q := queryFor("movements", financeProofWindow+"&kind=settlement&provenance=momo_ipn&limit=1")
	first, err := readFinanceList(ctx, tx, "movements", q, false)
	if err != nil || !first.HasMore || len(first.Items) != 1 {
		t.Fatalf("movements page: %+v %v", first, err)
	}
	q.Offset = 1
	second, err := readFinanceList(ctx, tx, "movements", q, false)
	full, fullErr := readFinanceList(ctx, tx, "movements", q, true)
	if err != nil || fullErr != nil || len(second.Items) != 1 || len(full.Items) != 5 ||
		!bytes.Equal(first.Items[0], full.Items[0]) || !bytes.Equal(second.Items[0], full.Items[1]) ||
		bytes.Equal(first.Items[0], second.Items[0]) || bytes.Contains(first.Items[0], []byte("TEST private")) {
		t.Fatalf("unstable, unmasked or incomplete movement page: %+v %+v %v %v", first, second, err, fullErr)
	}
	for report, raw := range map[string]string{"claims": "state=approved", "review-items": "status=resolved", "tenant-classes": "limit=100", "receipts": financeProofWindow + "&status=pending_render"} {
		list, err := readFinanceList(ctx, tx, report, queryFor(report, raw), false)
		if err != nil || len(list.Items) == 0 {
			t.Fatalf("%s: %+v %v", report, list, err)
		}
		for _, item := range list.Items {
			if bytes.Contains(item, []byte("TEST private")) {
				t.Fatalf("%s leaked private data: %s", report, item)
			}
		}
	}
	abandonment, err := readFinanceAbandonment(ctx, tx, queryFor("abandonment", financeProofWindow))
	if err != nil || abandonment.Created != 9 || abandonment.Paid != 5 || abandonment.Pending != 1 || abandonment.Failed != 1 ||
		abandonment.Cancelled != 1 || abandonment.Expired != 1 || abandonment.Rate.Value == nil ||
		*abandonment.Rate.Value != 4.0/9 || abandonment.Rate.Numerator != 4 || abandonment.Rate.Denominator != 9 {
		t.Fatalf("unexpected abandonment %+v: %v", abandonment, err)
	}
	empty, err := readFinanceAbandonment(ctx, tx, queryFor("abandonment", "from=1980-01-01T00:00:00Z&to=1980-01-02T00:00:00Z"))
	if err != nil || empty.Rate.Value != nil || empty.Created != 0 {
		t.Fatalf("unexpected empty cohort %+v: %v", empty, err)
	}

	wire, err := json.Marshal(cash)
	if err != nil {
		t.Fatal(err)
	}
	var jsonCash cashReport
	if err := json.Unmarshal(wire, &jsonCash); err != nil {
		t.Fatal(err)
	}
	csvData, _, err := renderFinanceExport("cash", "csv", cash)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(csvData[3:])).ReadAll()
	if err != nil || len(rows) != 7 || rows[3][0] != "total" || rows[3][4] != strconv.FormatInt(jsonCash.Totals.Net, 10) ||
		rows[3][7] != strconv.FormatInt(jsonCash.Totals.Payers, 10) {
		t.Fatalf("CSV totals mismatch: %v, %v", rows, err)
	}
	xlsx, _, err := renderFinanceExport("cash", "xlsx", cash)
	if err != nil {
		t.Fatal(err)
	}
	sheet := financeSheet(t, xlsx)
	for _, cell := range []string{fmt.Sprintf(`r="E4"><v>%d</v>`, jsonCash.Totals.Net), fmt.Sprintf(`r="H4"><v>%d</v>`, jsonCash.Totals.Payers)} {
		if !strings.Contains(sheet, cell) {
			t.Fatalf("XLSX totals mismatch: %s", cell)
		}
	}
	for _, table := range []string{"finance_money_movements", "finance_manual_claims", "finance_review_items", "payment_receipts", "finance_tenant_classifications", "finance_evidence_documents", "finance_evidence_links"} {
		_, err := repo.read.Exec(ctx, "SELECT * FROM public."+pgx.Identifier{table}.Sanitize()+" LIMIT 1")
		pgErr, ok := err.(*pgconn.PgError)
		if !ok || pgErr.Code != "42501" {
			t.Fatalf("reader base table %s: %v", table, err)
		}
	}
}

// Other suites replay older migrations in the shared proof database. Use a
// fresh database so the HTTP audit checks exercise the full migration chain.
func financeAuditPostgresRepo(t *testing.T) (*pgRepository, *pgxpool.Pool) {
	t.Helper()
	control := testPool(t, "LIVENTO_028_TEST_DATABASE_URL")
	ctx := t.Context()
	database := "cx2_audit_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := control.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{database}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	// This database lives inside the proof runner's disposable PostgreSQL
	// container and is removed with that container.
	cfg := control.Config()
	cfg.ConnConfig.Database = database
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("unable to configure CX-2 audit fixture")
	}
	t.Cleanup(db.Close)
	files, err := filepath.Glob("../../migrations/*.up.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("missing audit proof migrations: %v", err)
	}
	for _, file := range files {
		sql := a2MigrationSQL(t, filepath.Base(file))
		migration, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := migration.Exec(ctx, sql); err != nil {
			_ = migration.Rollback(ctx)
			t.Fatalf("apply %s: %v", filepath.Base(file), err)
		}
		if err := migration.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var suffix string
	if err := db.QueryRow(ctx, `SELECT left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)`).Scan(&suffix); err != nil {
		t.Fatal(err)
	}
	scopedPool := func(kind string) *pgxpool.Pool {
		t.Helper()
		scoped := cfg.Copy()
		scoped.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, "SET SESSION AUTHORIZATION "+pgx.Identifier{"platform_admin_" + kind + "_" + suffix}.Sanitize())
			return err
		}
		pool, err := pgxpool.NewWithConfig(ctx, scoped)
		if err != nil {
			t.Fatal("unable to configure restricted audit fixture pool")
		}
		t.Cleanup(pool.Close)
		return pool
	}
	return &pgRepository{read: scopedPool("read"), audit: scopedPool("audit")}, db
}

func TestFinancePostgresAudit(t *testing.T) {
	repo, db := financeAuditPostgresRepo(t)
	ctx := context.Background()
	allow, deny := uuid.NewString(), uuid.NewString()
	cfg := testConfig()
	cfg.Subjects = map[string]bool{allow: true, deny: true}
	cfg.FinanceReadSubjects = map[string]bool{allow: true}
	tokenFor := func(subject string) string {
		token, _, err := startSession(ctx, repo, cfg, subject, 5*time.Minute, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	allowedToken, deniedToken := tokenFor(allow), tokenFor(deny)
	h := newHandler(cfg, repo, time.Now)
	for _, path := range []string{"cash", "cash.csv", "movements", "movements.csv", "review-items", "claims", "receipts", "tenant-classes", "abandonment"} {
		path = adminPrefix + "finance/" + path
		report, _, label := financeRouteOf(path)
		raw := financeProofWindow
		if financeAuditQuery(report, financeQuery{}) == nil {
			raw = "limit=2&offset=1"
		}
		for _, tt := range []struct {
			subject, token, outcome string
			status                  int
		}{{allow, allowedToken, "allowed", 200}, {deny, deniedToken, "denied", 403}} {
			w := request(h, http.MethodGet, path+"?"+raw, tt.token)
			if w.Code != tt.status {
				t.Fatalf("%s %s: HTTP %d %s", label, tt.outcome, w.Code, w.Body.String())
			}
			q, err := parseFinanceQuery(report, raw, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			var from, to *time.Time
			var limit, offset *int
			err = db.QueryRow(ctx, `SELECT window_from,window_to,page_limit,page_offset FROM platform_admin_audit
     WHERE subject_id=$1 AND route=$2 AND outcome=$3`, tt.subject, label, tt.outcome).Scan(&from, &to, &limit, &offset)
			if err != nil {
				t.Fatal(err)
			}
			want := financeAuditQuery(report, q)
			if want == nil {
				if from != nil || to != nil || limit != nil || offset != nil {
					t.Fatalf("%s persisted windowless bounds", label)
				}
			} else if from == nil || to == nil || limit == nil || offset == nil || !from.Equal(want.From) || !to.Equal(want.To) || *limit != want.Limit || *offset != want.Offset {
				t.Fatalf("%s persisted incorrect audit bounds", label)
			}
		}
	}
}
