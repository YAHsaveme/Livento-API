package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
)

const (
	orderHTTPTenant  = "11111111-1111-4111-8111-111111111111"
	orderHTTPSession = "22222222-2222-4222-8222-222222222222"
)

type fakeOrderStore struct {
	readErr error
	putErr  error
	reads   int
	puts    int
	deleted []string
}

func (f *fakeOrderStore) LoadOrderIngestConfig(context.Context, string, string) (domain.OrderTrackingIngestConfig, error) {
	return domain.OrderTrackingIngestConfig{}, nil
}

func (f *fakeOrderStore) RecordOrderIntent(context.Context, domain.OrderIntentRecord) (domain.OrderIntentOutcome, error) {
	return domain.OrderIntentOutcome{}, nil
}

func (f *fakeOrderStore) GetOrderSettings(context.Context, string, string, time.Time) (domain.OrderSettingsView, error) {
	f.reads++
	return domain.OrderSettingsView{SessionStatus: "draft", Editable: true, Codes: []domain.OrderSettingsCode{}, Products: []domain.OrderSettingsProduct{}}, f.readErr
}

func (f *fakeOrderStore) PutOrderSettings(_ context.Context, _, _ string, in domain.OrderSettingsInput, _ time.Time) (domain.OrderSettingsView, error) {
	f.puts++
	return domain.OrderSettingsView{Enabled: in.Enabled}, f.putErr
}

func (f *fakeOrderStore) ReadOrderTracking(_ context.Context, _, _ string, now time.Time) (domain.OrderTrackingSnapshot, error) {
	f.reads++
	return domain.OrderTrackingSnapshot{ReadAt: now}, f.readErr
}

func (f *fakeOrderStore) SweepOrderTracking(context.Context, time.Time) (domain.OrderSweepCounts, error) {
	return domain.OrderSweepCounts{}, nil
}

func (f *fakeOrderStore) CanSweepOrderTracking(context.Context) (bool, error) { return true, nil }

// serveOrders mounts the facade behind the real WorkspaceContext middleware; the JWT grants roles per tenant.
func serveOrders(store *fakeOrderStore, roles map[string]string, method, tenant, path, body string) *httptest.ResponseRecorder {
	handler := NewAIRuntimeHandler(&rescueHandlerControl{}, nil)
	if store != nil {
		handler.SetOrderTracking(usecase.NewOrderTrackingService(store, nil))
	}
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/ai-runtime", func(r chi.Router) {
		r.Use(middleware.WorkspaceContext)
		handler.RegisterRoutes(r)
	})
	tenants := make([]string, 0, len(roles))
	for id := range roles {
		tenants = append(tenants, id)
	}
	ctx := context.WithValue(context.Background(), middleware.UserIDKey, "user-1")
	ctx = context.WithValue(ctx, middleware.TenantIDsKey, tenants)
	ctx = context.WithValue(ctx, middleware.TenantRolesKey, roles)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/workspaces/"+tenant+"/ai-runtime/sessions/"+orderHTTPSession+path, strings.NewReader(body)).WithContext(ctx)
	router.ServeHTTP(rec, req)
	return rec
}

func TestOrderTrackingRoutesDisabledByDefault(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/order-tracking"}, {http.MethodGet, "/order-tracking/settings"}, {http.MethodPut, "/order-tracking/settings"},
	} {
		rec := serveOrders(nil, map[string]string{orderHTTPTenant: "owner"}, tc.method, orderHTTPTenant, tc.path, `{"enabled":false,"codes":[]}`)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "ORDER_TRACKING_DISABLED") || rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestOrderTrackingRolesAndTenantMembership(t *testing.T) {
	store := &fakeOrderStore{}
	body := `{"enabled":false,"codes":[]}`
	cases := []struct {
		role, method, path string
		want               int
	}{
		{"owner", http.MethodGet, "/order-tracking", 200},
		{"admin", http.MethodGet, "/order-tracking/settings", 200},
		{"operator", http.MethodGet, "/order-tracking", 200},
		{"operator", http.MethodGet, "/order-tracking/settings", 200},
		{"operator", http.MethodPut, "/order-tracking/settings", 403},
		{"member", http.MethodGet, "/order-tracking", 403},
		{"viewer", http.MethodGet, "/order-tracking/settings", 403},
		{"owner", http.MethodPut, "/order-tracking/settings", 200},
		{"admin", http.MethodPut, "/order-tracking/settings", 200},
	}
	for _, tc := range cases {
		rec := serveOrders(store, map[string]string{orderHTTPTenant: tc.role}, tc.method, orderHTTPTenant, tc.path, body)
		if rec.Code != tc.want {
			t.Errorf("%s %s %s: %d %s", tc.role, tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
	// An owner of another workspace is refused by the membership middleware before any store work.
	before := store.reads + store.puts
	other := "99999999-9999-4999-8999-999999999999"
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		path := "/order-tracking"
		if method == http.MethodPut {
			path = "/order-tracking/settings"
		}
		if rec := serveOrders(store, map[string]string{other: "owner"}, method, orderHTTPTenant, path, body); rec.Code != http.StatusForbidden {
			t.Fatalf("cross-tenant %s: %d %s", method, rec.Code, rec.Body.String())
		}
	}
	if store.reads+store.puts != before {
		t.Fatal("a cross-tenant request must not reach the store")
	}
}

func TestOrderTrackingErrorMapping(t *testing.T) {
	roles := map[string]string{orderHTTPTenant: "owner"}
	cases := []struct {
		store      *fakeOrderStore
		method     string
		path, body string
		status     int
		code       string
	}{
		{&fakeOrderStore{readErr: domain.ErrOrderTrackingExpired}, http.MethodGet, "/order-tracking", "", 410, "ORDER_TRACKING_EXPIRED"},
		{&fakeOrderStore{readErr: domain.ErrOrderTrackingSessionNotFound}, http.MethodGet, "/order-tracking", "", 404, "SESSION_NOT_FOUND"},
		{&fakeOrderStore{readErr: context.DeadlineExceeded}, http.MethodGet, "/order-tracking", "", 503, "ORDER_TRACKING_UNAVAILABLE"},
		{&fakeOrderStore{putErr: domain.ErrOrderTrackingLocked}, http.MethodPut, "/order-tracking/settings", `{"enabled":false,"codes":[]}`, 409, "ORDER_TRACKING_LOCKED"},
		{&fakeOrderStore{}, http.MethodPut, "/order-tracking/settings", `{"enabled":true,"codes":[]}`, 400, "VALIDATION_FAILED"},
		{&fakeOrderStore{}, http.MethodPut, "/order-tracking/settings", `{"enabled":true,"unknown":1}`, 400, "VALIDATION_FAILED"},
	}
	for _, tc := range cases {
		rec := serveOrders(tc.store, roles, tc.method, orderHTTPTenant, tc.path, tc.body)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("%s %s -> %d %s, want %d %s", tc.method, tc.path, rec.Code, rec.Body.String(), tc.status, tc.code)
		}
	}
	rec := serveOrders(&fakeOrderStore{}, roles, http.MethodPut, orderHTTPTenant, "/order-tracking/settings", `{"enabled":true,"codes":[]}`)
	if !strings.Contains(rec.Body.String(), "Hãy đặt ít nhất một mã chốt") || strings.Contains(rec.Body.String(), "order tracking: invalid settings") {
		t.Fatalf("validation message must be the Vietnamese sentence only: %s", rec.Body.String())
	}
}

func (f *fakeOrderStore) ListOrderClosers(context.Context, string, string, int, time.Time) (domain.OrderClosersSnapshot, error) {
	f.reads++
	return domain.OrderClosersSnapshot{Closers: []domain.OrderCloser{}}, f.readErr
}

func (f *fakeOrderStore) DeleteOrderClosers(_ context.Context, _, _, authorID string) (int64, error) {
	f.deleted = append(f.deleted, authorID)
	return 2, nil
}

func (f *fakeOrderStore) SweepOrderClosers(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

func TestOrderTrackingClosersRolesAndDelete(t *testing.T) {
	store := &fakeOrderStore{}
	for _, tc := range []struct {
		role, method, path string
		want               int
	}{
		{"owner", http.MethodGet, "/order-tracking/closers", 200},
		{"admin", http.MethodGet, "/order-tracking/closers?limit=50", 200},
		{"operator", http.MethodGet, "/order-tracking/closers", 200},
		{"member", http.MethodGet, "/order-tracking/closers", 403},
		{"viewer", http.MethodDelete, "/order-tracking/closers", 403},
		{"operator", http.MethodDelete, "/order-tracking/closers", 403},
		{"owner", http.MethodGet, "/order-tracking/closers?limit=0", 400},
		{"owner", http.MethodGet, "/order-tracking/closers?limit=abc", 400},
		{"owner", http.MethodDelete, "/order-tracking/closers?author_id=123", 200},
		{"admin", http.MethodDelete, "/order-tracking/closers", 200},
	} {
		rec := serveOrders(store, map[string]string{orderHTTPTenant: tc.role}, tc.method, orderHTTPTenant, tc.path, "")
		if rec.Code != tc.want {
			t.Errorf("%s %s %s: %d %s", tc.role, tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if tc.want == 200 && rec.Header().Get("Cache-Control") != "private, no-store" {
			t.Errorf("%s %s: closers must never be cached", tc.method, tc.path)
		}
	}
	if len(store.deleted) != 2 || store.deleted[0] != "123" || store.deleted[1] != "" {
		t.Fatalf("delete must pass the author filter through, got %q", store.deleted)
	}
	other := "99999999-9999-4999-8999-999999999999"
	before := store.reads
	if rec := serveOrders(store, map[string]string{other: "owner"}, http.MethodGet, orderHTTPTenant, "/order-tracking/closers", ""); rec.Code != http.StatusForbidden || store.reads != before {
		t.Fatalf("cross-tenant read must be refused before the store: %d", rec.Code)
	}
	if rec := serveOrders(nil, map[string]string{orderHTTPTenant: "owner"}, http.MethodGet, orderHTTPTenant, "/order-tracking/closers", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("flag off must answer 404, got %d", rec.Code)
	}
}
