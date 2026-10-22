package notification_test

import (
	"context"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/customer-service/internal/notification"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/pkg/eventbus"
	"net/url"
	"os"
	"sync"
	"testing"
)

func TestTerminalIntentRepairsMissingKafkaWithoutHistoricalBackfill(t *testing.T) {
	dsn := os.Getenv("LIVENTO_COMPLETION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set isolated completion DSN")
	}
	u, e := url.Parse(dsn)
	if e != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Port() == "5432" || (u.Path != "/completion_test" && u.Path != "/livento_completion_verify") {
		t.Fatal("isolated non5432 completion database required")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	user, tenant, host, cfg, session, history := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'fake')`, user, user+"@invalid.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1,'QA',$2,$3)`, tenant, "qa-terminal-"+tenant, user)
	defer func() {
		_, _ = db.Exec(ctx, `DELETE FROM tenants WHERE id=$1`, tenant)
		_, _ = db.Exec(ctx, `DELETE FROM users WHERE id=$1`, user)
	}()
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'owner')`, tenant, user)
	exec(`INSERT INTO ai_hosts(id,tenant_id,name) VALUES($1,$2,'QA')`, host, tenant)
	exec(`INSERT INTO ai_host_configs(id,ai_host_id,tenant_id,version,status) VALUES($1,$2,$3,1,'active')`, cfg, host, tenant)
	for _, id := range []string{session, history} {
		exec(`INSERT INTO stream_sessions(id,tenant_id,ai_host_id,ai_host_config_id,title,platform,platform_account_id,status,scheduled_start_at) VALUES($1,$2,$3,$4,'QA','tiktok','fixture',$5,now())`, id, tenant, host, cfg, map[bool]string{true: "ended", false: "draft"}[id == history])
	}
	var count int
	if err = db.QueryRow(ctx, `SELECT count(*) FROM terminal_notification_intents WHERE tenant_id=$1`, tenant).Scan(&count); err != nil || count != 0 {
		t.Fatal("historical terminal insert was backfilled", err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE stream_sessions SET status='ended',actual_end_at=now() WHERE id=$1`, session); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow(ctx, `SELECT count(*) FROM terminal_notification_intents WHERE tenant_id=$1`, tenant).Scan(&count); err != nil || count != 0 {
		t.Fatal("rollback leaked intent", err)
	}
	exec(`UPDATE stream_sessions SET status='ended',actual_end_at=now() WHERE id=$1`, session)
	notifier := notification.NewOutboxNotifier(repository.NewPostgresRepository(db), false)
	// A terminal->terminal correction of a historical session must never create an intent.
	exec(`UPDATE stream_sessions SET status='failed' WHERE id=$1`, history)
	if err = db.QueryRow(ctx, `SELECT count(*) FROM terminal_notification_intents WHERE tenant_id=$1 AND session_id=$2`, tenant, history).Scan(&count); err != nil || count != 0 {
		t.Fatal("historical terminal correction created an intent", err)
	}
	// Settle delay: a fresh intent is left for Kafka first.
	if n, e := notification.ReconcileTerminalIntents(ctx, db, notifier, 20); e != nil || n != 0 {
		t.Fatal("fresh intent processed before settle delay", n, e)
	}
	exec(`UPDATE terminal_notification_intents SET created_at=now()-interval '1 minute' WHERE tenant_id=$1`, tenant)
	// No Kafka handler call: simulate broker outage and process restart after terminal commit.
	var replicas sync.WaitGroup
	failures := make(chan error, 2)
	for range 2 {
		replicas.Add(1)
		go func() {
			defer replicas.Done()
			_, e := notification.ReconcileTerminalIntents(ctx, db, notifier, 20)
			failures <- e
		}()
	}
	replicas.Wait()
	close(failures)
	for e := range failures {
		if e != nil {
			t.Fatal(e)
		}
	}

	if _, err = notification.ReconcileTerminalIntents(ctx, db, notifier, 20); err != nil {
		t.Fatal(err)
	}
	// A delayed Kafka message must be harmless after durable repair.
	if err = notification.SessionEndedHandler(db, notifier)(ctx, eventbus.Event{TenantID: tenant, SessionID: session, EventType: "stream.session.ended"}); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE tenant_id=$1 AND template='session_ended'`, tenant).Scan(&count); err != nil || count != 1 {
		t.Fatal("repair/late event must enqueue exactly once", err)
	}
	// A poison intent (session not terminal) backs off and does not starve a healthy later one.
	poison, healthy := uuid.NewString(), uuid.NewString()
	for _, id := range []string{poison, healthy} {
		exec(`INSERT INTO stream_sessions(id,tenant_id,ai_host_id,ai_host_config_id,title,platform,platform_account_id,status,scheduled_start_at) VALUES($1,$2,$3,$4,'QA','tiktok','fixture','draft',now())`, id, tenant, host, cfg)
	}
	exec(`INSERT INTO terminal_notification_intents(tenant_id,session_id,created_at) VALUES($1,$2,now()-interval '3 minute')`, tenant, poison)
	exec(`UPDATE stream_sessions SET status='ended',actual_end_at=now() WHERE id=$1`, healthy)
	exec(`UPDATE terminal_notification_intents SET created_at=now()-interval '2 minute' WHERE session_id=$1`, healthy)
	n, e := notification.ReconcileTerminalIntents(ctx, db, notifier, 20)
	if e == nil || n != 1 {
		t.Fatal("poison intent must fail once while healthy one is processed", n, e)
	}
	var attempts int
	if err = db.QueryRow(ctx, `SELECT attempts FROM terminal_notification_intents WHERE session_id=$1 AND processed_at IS NULL AND next_attempt_at>now()`, poison).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatal("poison intent did not back off", err)
	}
	exec(`DELETE FROM terminal_notification_intents WHERE session_id=$1`, poison)
	exec(`DELETE FROM email_outbox WHERE tenant_id=$1`, tenant)
	exec(`UPDATE terminal_notification_intents SET processed_at=NULL WHERE tenant_id=$1`, tenant)
	if _, err = notification.ReconcileTerminalIntents(ctx, db, notifier, 20); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE tenant_id=$1`, tenant).Scan(&count); err != nil || count != 0 {
		t.Fatal("retention replay resent old mail", err)
	}
	if err = db.QueryRow(ctx, `SELECT count(*) FROM notification_inbox WHERE tenant_id=$1`, tenant).Scan(&count); err != nil || count != 2 {
		t.Fatal("repair inbox not atomic or deduped", err)
	}
}
