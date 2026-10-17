package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

type fakeHistoryRepo struct {
	got    domain.HistoryFilter
	result *domain.HistoryResult
}

func (f *fakeHistoryRepo) ListHistory(_ context.Context, filter domain.HistoryFilter) (*domain.HistoryResult, error) {
	f.got = filter
	return f.result, nil
}

func historyRouter(t *testing.T, repo domain.HistoryRepository) (*chi.Mux, string) {
	t.Helper()
	cfg := config.JWTConfig{Secret: "history-secret"}
	router := chi.NewRouter()
	NewStreamHandler(nil, cfg).WithHistory(repo).RegisterRoutes(router)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, middleware.Claims{
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		TokenType:        "access", UserID: "u1", TenantIDs: []string{"tenant-1"}, TenantRoles: map[string]string{"tenant-1": "viewer"},
	}).SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	return router, token
}

func historyGet(router http.Handler, token, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestHistoryEndpointIsReadOnlyForAnyMemberAndScopedToTheTenant(t *testing.T) {
	repo := &fakeHistoryRepo{result: &domain.HistoryResult{Items: []*domain.HistoryItem{}, Summary: &domain.HistorySummary{}}}
	router, token := historyRouter(t, repo)

	rec := historyGet(router, token, "/workspaces/tenant-1/streams/history?limit=5&status=failed")
	if rec.Code != http.StatusOK || repo.got.TenantID != "tenant-1" || repo.got.Limit != 5 || repo.got.Status != domain.StatusFailed {
		t.Fatalf("status = %d filter = %+v body = %s", rec.Code, repo.got, rec.Body.String())
	}
	if rec := historyGet(router, token, "/workspaces/tenant-2/streams/history"); rec.Code != http.StatusForbidden {
		t.Fatalf("another tenant's history must be refused: %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/workspaces/tenant-1/streams/history", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
}

func TestHistoryEndpointRejectsBadQueries(t *testing.T) {
	repo := &fakeHistoryRepo{result: &domain.HistoryResult{Items: []*domain.HistoryItem{}, Summary: &domain.HistorySummary{}}}
	router, token := historyRouter(t, repo)
	for _, q := range []string{
		"?from=yesterday",
		"?status=bogus",
		"?cursor=not-a-cursor",
		"?from=2020-01-01T00:00:00Z&to=2026-01-01T00:00:00Z", // window over 366 days
		"?from=2026-02-01T00:00:00Z&to=2026-01-01T00:00:00Z", // inverted
	} {
		if rec := historyGet(router, token, "/workspaces/tenant-1/streams/history"+q); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d body = %s", q, rec.Code, rec.Body.String())
		}
	}
}

func TestHistoryResponseNeverCarriesZeroForMissingData(t *testing.T) {
	repo := &fakeHistoryRepo{result: &domain.HistoryResult{
		Items:   []*domain.HistoryItem{{ID: "s1", Title: "A", Status: domain.StatusEnded, EndReason: domain.EndReasonUnknown, EndReasonLabel: "Không rõ lý do"}},
		Summary: &domain.HistorySummary{Sessions: 1, NotMeasured: []string{"viewers", "orders", "revenue"}},
	}}
	router, token := historyRouter(t, repo)
	body := historyGet(router, token, "/workspaces/tenant-1/streams/history").Body.String()
	for _, want := range []string{`"duration_ms":null`, `"credit_used_ms":null`, `"live_duration_ms":null`, `"normal_end_rate":null`, `"not_measured":["viewers","orders","revenue"]`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	if strings.Contains(body, "viewer_count") {
		t.Fatal("no viewer data in the history")
	}
}

// the static /history path must win over /{sessionID}
func TestHistoryRouteIsNotSwallowedBySessionRoute(t *testing.T) {
	repo := &fakeHistoryRepo{result: &domain.HistoryResult{Items: []*domain.HistoryItem{}, Summary: &domain.HistorySummary{}}}
	router, token := historyRouter(t, repo)
	if rec := historyGet(router, token, "/workspaces/tenant-1/streams/history"); rec.Code != http.StatusOK {
		t.Fatalf("history was routed as a session id: %d %s", rec.Code, rec.Body.String())
	}
}
