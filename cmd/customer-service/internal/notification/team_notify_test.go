package notification_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/notification"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
)

func TestParseTeamEmails(t *testing.T) {
	got, err := notification.ParseTeamEmails(" a@x.vn, B@x.vn ,a@X.vn,")
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"nope", "Name <a@x.vn>", "a@x.vn\r\nBcc: z@x.vn", "a@x.vn,b@x.vn,c@x.vn,d@x.vn,e@x.vn,f@x.vn"} {
		if _, err := notification.ParseTeamEmails(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if got, err := notification.ParseTeamEmails(""); err != nil || len(got) != 0 {
		t.Fatal("empty list must be fine")
	}
}

func TestTeamTemplateEscapesAndLeaksNothing(t *testing.T) {
	payload := map[string]any{"order_code": "AB12CD34", "order_type": "photo", "quantity": 12, "due_hours": 48,
		"product_name": "<script>x</script>\"\r\nBcc: evil@x.vn", "product_type": "Mỹ phẩm", "admin_url": "https://admin.example.vn/queue"}
	for _, tpl := range []string{"media_team_new_order", "media_team_info_replied", "media_team_fix_requested"} {
		subject, body, _, err := notification.RenderMessage(tpl, payload)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(subject, "\r\n") || strings.Contains(subject, "script") || strings.Contains(body, "<script>") {
			t.Fatalf("%s: unsafe output %q", tpl, subject)
		}
		for _, want := range []string{"AB12CD34", "48 giờ", "https://admin.example.vn/queue"} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s: missing %q", tpl, want)
			}
		}
	}
	_, body, _, _ := notification.RenderMessage("media_team_new_order", map[string]any{"order_code": "X", "order_type": "video", "admin_url": "javascript:alert(1)"})
	if strings.Contains(body, "javascript:") {
		t.Fatal("non-https link rendered")
	}
}

type failingTeam struct{}

func (failingTeam) MediaTeamEvent(context.Context, pgx.Tx, string, string, map[string]any, string) error {
	return errors.New("boom")
}

func TestTeamNotifyOnOrderCreateReplyAndFailure(t *testing.T) {
	dsn := os.Getenv("LIVENTO_M5_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVENTO_M5_TEST_DATABASE_URL")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	user, tenant := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'x')`, user, user+"@example.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1,'T',$2,$3)`, tenant, "t-"+tenant, user)
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'owner')`, tenant, user)
	count := func(tpl string) (n int) {
		t.Helper()
		if err := db.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE tenant_id=$1 AND template=$2 AND recipient_user_id IS NULL`, tenant, tpl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	newOrder := func(repo *repository.PostgresRepository) *domain.MediaOrder {
		t.Helper()
		id := uuid.NewString()
		o := &domain.MediaOrder{ID: id, TenantID: tenant, CreatedBy: user, OrderType: "photo", Quantity: 3, UnitsCharged: 3,
			Form: []byte(`{"product_name":"Kem dưỡng","product_type":"Mỹ phẩm"}`), IdempotencyKey: "k-" + id, RequestHash: "h", ConsumeKey: "ck-" + id}
		attempt, err := repo.BeginMediaIntent(ctx, o, user)
		if err != nil {
			t.Fatal(err)
		}
		if err = repo.InsertMediaOrder(ctx, o, attempt, nil); err != nil {
			t.Fatalf("an order must be created whatever the team notifier does: %v", err)
		}
		return o
	}
	base := repository.NewPostgresRepository(db)
	team := notification.NewTeamNotifier(base, []string{"a@team.test", "b@team.test"}, "https://admin.example.vn/q")

	newOrder(base) // flag off: no notifier installed
	if n := count("media_team_new_order"); n != 0 {
		t.Fatalf("off: %d", n)
	}
	newOrder(base.WithMediaTeamNotifier(failingTeam{}))
	if n := count("media_team_new_order"); n != 0 {
		t.Fatalf("failing notifier left %d rows", n)
	}
	o := newOrder(base.WithMediaTeamNotifier(team))
	if n := count("media_team_new_order"); n != 2 {
		t.Fatalf("one email per recipient, got %d", n)
	}
	// replaying the same event queues nothing new
	tx, _ := db.Begin(ctx)
	_, _ = tx.Exec(ctx, `SELECT set_config('app.current_tenant',$1,true)`, tenant)
	if err := team.MediaTeamEvent(ctx, tx, tenant, "media_team_new_order", map[string]any{}, o.ID+":1"); err != nil {
		t.Fatal(err)
	}
	_ = tx.Commit(ctx)
	if n := count("media_team_new_order"); n != 2 {
		t.Fatalf("replay duplicated: %d", n)
	}
	exec(`UPDATE media_orders SET status='needs_info' WHERE id=$1`, o.ID)
	if _, err := base.ReplyMediaInfo(ctx, tenant, o.ID, user, "đã bổ sung", nil); err != nil {
		t.Fatal(err)
	}
	if n := count("media_team_info_replied"); n != 2 {
		t.Fatalf("reply: %d", n)
	}
}
