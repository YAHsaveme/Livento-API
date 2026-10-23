package notification_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	delivery "github.com/livento/livento/cmd/customer-service/internal/delivery/http"
	"github.com/livento/livento/cmd/customer-service/internal/notification"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/eventbus"
)

func TestCompletionTerminalEmailReplayRetentionAndBillingIsolation(t *testing.T) {
	dsn := os.Getenv("LIVENTO_COMPLETION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVENTO_COMPLETION_TEST_DATABASE_URL for isolated PG completion suite")
	}
	parsed, parseErr := url.Parse(dsn)
	if parseErr != nil || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "5432" || (parsed.Path != "/completion_test" && parsed.Path != "/livento_completion_verify") {
		t.Fatal("isolated port55432 required")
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
			t.Fatal(err)
		}
	}
	user, tenant, host, cfg, session := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'fake')`, user, user+"@invalid.test")
	exec(`INSERT INTO tenants(id,name,slug,created_by) VALUES($1,'Fixture',$2,$3)`, tenant, "completion-"+tenant, user)
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'owner')`, tenant, user)
	exec(`INSERT INTO ai_hosts(id,tenant_id,name) VALUES($1,$2,'Fixture')`, host, tenant)
	exec(`INSERT INTO ai_host_configs(id,ai_host_id,tenant_id,version,status) VALUES($1,$2,$3,1,'active')`, cfg, host, tenant)
	exec(`INSERT INTO stream_sessions(id,tenant_id,ai_host_id,ai_host_config_id,title,platform,platform_account_id,status,scheduled_start_at,actual_start_at,actual_end_at)
 VALUES($1,$2,$3,$4,'Fixture','tiktok','fixture','ended',now()-interval '6 minutes',now()-interval '6 minutes',now())`, session, tenant, host, cfg)
	repo := repository.NewPostgresRepository(db)
	handler := notification.SessionEndedHandler(db, notification.NewOutboxNotifier(repo, false))
	event := eventbus.Event{EventID: uuid.NewString(), EventType: "stream.session.ended", TenantID: tenant, SessionID: session, Payload: map[string]any{"ended_reason": "secret provider error must not be rendered"}}
	if err = handler(ctx, event); err != nil {
		t.Fatal(err)
	}
	if err = handler(ctx, event); err != nil {
		t.Fatal(err)
	}
	var count int
	queryCount := func() {
		if err = db.QueryRow(ctx, `SELECT count(*) FROM email_outbox WHERE tenant_id=$1 AND template='session_ended'`, tenant).Scan(&count); err != nil {
			t.Fatal(err)
		}
	}
	queryCount()
	if count != 1 {
		t.Fatalf("replay duplicated email: %d", count)
	}
	var payload []byte
	if err = db.QueryRow(ctx, `SELECT payload FROM email_outbox WHERE tenant_id=$1 AND template='session_ended'`, tenant).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(payload), "secret provider") || strings.Contains(string(payload), "credit_used_ms") {
		t.Fatal("untrusted event or unknown quantity became a customer fact")
	}
	if !strings.Contains(string(payload), `"outcome": "terminal_unknown"`) {
		t.Fatalf("unknown reason must not claim completion: %s", payload)
	}
	// Failed preparation keeps the existing inbox kind and dedupe contract.
	prelive := uuid.NewString()
	exec(`INSERT INTO stream_sessions(id,tenant_id,ai_host_id,ai_host_config_id,title,platform,platform_account_id,status,scheduled_start_at,actual_end_at)
 VALUES($1,$2,$3,$4,'Failed preparation','tiktok','fixture','failed',now()+interval '30 minutes',now())`, prelive, tenant, host, cfg)
	failedEvent := event
	failedEvent.SessionID = prelive
	failedEvent.EventType = "stream.session.failed"
	if err = handler(ctx, failedEvent); err != nil {
		t.Fatal(err)
	}
	if err = handler(ctx, failedEvent); err != nil {
		t.Fatal(err)
	}
	var inboxOutcome string
	if err = db.QueryRow(ctx, `SELECT outcome FROM notification_inbox WHERE tenant_id=$1 AND resource_id=$2`, tenant, prelive).Scan(&inboxOutcome); err != nil || inboxOutcome != "failed_to_start" {
		t.Fatalf("prelive inbox %q %v", inboxOutcome, err)
	}
	var failedCount int
	if err = db.QueryRow(ctx, `SELECT count(*) FROM session_email_receipts WHERE tenant_id=$1 AND session_id=$2`, tenant, prelive).Scan(&failedCount); err != nil || failedCount != 1 {
		t.Fatalf("dedupe %d %v", failedCount, err)
	}
	exec(`DELETE FROM email_outbox WHERE tenant_id=$1`, tenant)
	event.EventType = "stream.session.failed"
	if err = handler(ctx, event); err != nil {
		t.Fatal(err)
	}
	queryCount()
	if count != 0 {
		t.Fatal("old replay after retention re-emailed")
	}
	event.TenantID = uuid.NewString()
	if err = handler(ctx, event); err == nil {
		t.Fatal("wrong-tenant event accepted")
	}

	order := uuid.NewString()
	exec(`INSERT INTO payment_orders(id,tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,paid_at)
 SELECT $1,$2,$3,id,'payos',$4,$4,49000,'paid',now()+interval '1 day',now() FROM service_plans WHERE code='day'`, order, tenant, user, "fixture-"+order)
	var orderCount int
	if err = db.QueryRow(ctx, `SELECT count(*) FROM payment_orders WHERE id=$1`, order).Scan(&orderCount); err != nil || orderCount != 1 {
		t.Fatalf("order fixture missing %v", err)
	}
	jwtCfg := config.JWTConfig{Secret: "fixture-no-real-secret", RequireTokenType: true, RequireAccountVerification: true}
	router := chi.NewRouter()
	delivery.NewHandler(usecase.NewCustomerUsecase(repo, nil, nil, nil, usecase.Config{}), jwtCfg).RegisterRoutes(router)
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": user, "token_type": "access", "email_verified": true, "legal_version": "2026-10-21", "tenant_ids": []string{tenant}, "tenant_roles": map[string]string{tenant: "owner"}, "exp": time.Now().Add(time.Minute).Unix()}).SignedString([]byte(jwtCfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	request := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+signed)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	prefix := "/api/v1/workspaces/" + tenant + "/billing"
	res := request(prefix + "/orders?limit=25&offset=0")
	if res.Code != 200 {
		t.Fatalf("list: %d %s", res.Code, res.Body)
	}
	var list struct {
		Data struct {
			Orders []struct {
				ID string `json:"id"`
			} `json:"orders"`
		} `json:"data"`
	}
	if err = json.Unmarshal(res.Body.Bytes(), &list); err != nil || len(list.Data.Orders) != 1 || list.Data.Orders[0].ID != order {
		t.Fatalf("list mismatch: %s err%v", res.Body, err)
	}
	res = request(prefix + "/orders/" + order + "/receipt")
	if res.Code != 200 || !strings.Contains(res.Body.String(), "Không phải hóa đơn VAT") || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("receipt: %d %s", res.Code, res.Body)
	}
	res = request("/api/v1/workspaces/" + uuid.NewString() + "/billing/orders/" + order + "/receipt")
	if res.Code != 403 && res.Code != 404 {
		t.Fatalf("cross tenant receipt: %d", res.Code)
	}

	for _, resource := range []string{"products", "variants", "claims", "scripts", "sessions"} {
		result := request(prefix + "/data-export?resource=" + resource)
		if result.Code != 200 {
			t.Fatalf("export %s: %d %s", resource, result.Code, result.Body)
		}
	}
	exec(`INSERT INTO product_catalog_items(tenant_id,name) SELECT $1,'fixture product' FROM generate_series(1,101)`, tenant)
	first := request(prefix + "/data-export?resource=products")
	var page struct {
		Data struct {
			Records    []json.RawMessage `json:"records"`
			NextCursor string            `json:"next_cursor"`
		} `json:"data"`
	}
	if err = json.Unmarshal(first.Body.Bytes(), &page); err != nil || len(page.Data.Records) != 100 || page.Data.NextCursor == "" {
		t.Fatalf("export page: %s %v", first.Body, err)
	}
	second := request(prefix + "/data-export?resource=products&after=" + page.Data.NextCursor)
	if err = json.Unmarshal(second.Body.Bytes(), &page); err != nil || len(page.Data.Records) != 1 || page.Data.NextCursor != "" {
		t.Fatalf("export next page: %s %v", second.Body, err)
	}
	other := uuid.NewString()
	exec(`INSERT INTO users(id,email,password_hash) VALUES($1,$2,'fake')`, other, other+"@invalid.test")
	exec(`INSERT INTO tenant_members(tenant_id,user_id,role) VALUES($1,$2,'viewer')`, tenant, other)
	signed, err = jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"user_id": other, "token_type": "access", "email_verified": true, "legal_version": "2026-10-21", "tenant_ids": []string{tenant}, "tenant_roles": map[string]string{tenant: "owner"}, "exp": time.Now().Add(time.Minute).Unix()}).SignedString([]byte(jwtCfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	if result := request(prefix + "/data-export?resource=sessions"); result.Code != 403 {
		t.Fatalf("viewer with stale owner claims exported workspace: %d", result.Code)
	}
	res = request(prefix + "/orders?limit=25&limit=1")
	if res.Code != 400 {
		t.Fatalf("duplicate query accepted: %d", res.Code)
	}
}
