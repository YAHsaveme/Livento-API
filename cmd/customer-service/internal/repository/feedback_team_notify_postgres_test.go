package repository_test

import (
	"context"
	"encoding/json"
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

type failingFeedbackTeam struct{}

func (failingFeedbackTeam) TeamEvent(context.Context, pgx.Tx, string, string, map[string]any, string) error {
	return errors.New("boom")
}

// TestFeedbackTeamNotifyOnNewSubmissionOnly mirrors TestTeamNotifyOnOrderCreateReplyAndFailure: a new submission queues
// one email per team recipient inside the feedback transaction, an idempotent replay queues nothing, and every email
// problem is best effort — the submission itself always commits.
func TestFeedbackTeamNotifyOnNewSubmissionOnly(t *testing.T) {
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
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1,'Góp ý fixture',$2,$3)`, tenant, "fb-"+tenant, user)
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'owner')`, tenant, user)
	count := func(tpl string) (n int) {
		t.Helper()
		if err := db.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE tenant_id=$1 AND template=$2 AND recipient_user_id IS NULL`, tenant, tpl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	rating := 4
	in := domain.FeedbackInput{Category: "product", Rating: &rating, Message: "Góp ý 😊 từ fixture", AllowFollowUp: true}
	submit := func(repo *repository.PostgresRepository, key string) *domain.Feedback {
		t.Helper()
		f, created, err := repo.SubmitFeedback(ctx, tenant, user, key, in)
		if err != nil {
			t.Fatal(err)
		}
		if !created {
			t.Fatal("a fresh submission must be created")
		}
		return f
	}
	base := repository.NewPostgresRepository(db)
	team := notification.NewTeamNotifier(base, []string{"a@team.test", "b@team.test"}, "https://admin.example.vn/feedback")

	submit(base, "") // flag off: no notifier installed
	if n := count("feedback_team_new"); n != 0 {
		t.Fatalf("off: %d", n)
	}
	submit(base.WithFeedbackTeamNotifier(failingFeedbackTeam{}), "fb-fail") // enqueue failure must not fail the submission
	if n := count("feedback_team_new"); n != 0 {
		t.Fatalf("failing notifier left %d rows", n)
	}
	f := submit(base.WithFeedbackTeamNotifier(team), "fb-1")
	if n := count("feedback_team_new"); n != 2 {
		t.Fatalf("one email per recipient, got %d", n)
	}
	// A replay with the same idempotency key returns the original record and queues nothing new.
	replayed, created, err := base.SubmitFeedback(ctx, tenant, user, "fb-1", in)
	if err != nil || created || replayed.ID != f.ID {
		t.Fatalf("replay must return the original: created=%v err=%v", created, err)
	}
	if n := count("feedback_team_new"); n != 2 {
		t.Fatalf("replay duplicated: %d", n)
	}
	// The queue payload shows what the admin Feedback page shows, and no private identifier beyond it.
	var payload []byte
	if err := db.QueryRow(ctx, `SELECT payload FROM email_outbox WHERE tenant_id=$1 AND template='feedback_team_new' LIMIT 1`, tenant).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(payload, &stored); err != nil {
		t.Fatal(err)
	}
	if stored["category"] != "product" || stored["rating"] != float64(rating) || stored["message_excerpt"] != "Góp ý 😊 từ fixture" ||
		stored["workspace_name"] != "Góp ý fixture" || stored["allow_follow_up"] != true {
		t.Fatalf("unexpected payload: %s", payload)
	}
	if _, ok := stored["created_at"]; !ok {
		t.Fatalf("payload missing created_at: %s", payload)
	}
	data := string(payload)
	for _, secret := range []string{user, "@example.test"} {
		if strings.Contains(data, secret) {
			t.Fatal("payload leaked a private identifier")
		}
	}
	// The sending worker must be allowed to deliver a team row with no recipient user (same rule as media_team_).
	if _, err := db.Exec(ctx, `UPDATE email_outbox SET status='sending', attempts=1, locked_until=CURRENT_TIMESTAMP + interval '2 minutes' WHERE tenant_id=$1 AND template='feedback_team_new'`, tenant); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(ctx, `SELECT id FROM email_outbox WHERE tenant_id=$1 AND template='feedback_team_new'`, tenant)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if valid, err := base.IsClaimValid(ctx, id, 1); err != nil || !valid {
			t.Fatalf("team row %s must stay deliverable: valid=%v err=%v", id, valid, err)
		}
	}
}
