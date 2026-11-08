package httpdelivery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

type fakeWallet struct {
	view   domain.WalletView
	err    error
	tenant string
}

func (f *fakeWallet) WalletView(_ context.Context, tenantID string) (domain.WalletView, error) {
	f.tenant = tenantID
	return f.view, f.err
}

func walletRouter(t *testing.T, reader domain.WalletReader) (http.Handler, string, string, string) {
	t.Helper()
	const secret = "0123456789abcdef0123456789abcdef"
	mine, other := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	now := time.Now()
	claims := middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: "u", IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute))},
		TokenType: "access", UserID: "u", TenantIDs: []string{mine}, TenantRoles: map[string]string{mine: "owner"}}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(nil, config.JWTConfig{Secret: secret})
	if reader != nil {
		h.WithWalletReader(reader)
	}
	router := chi.NewRouter()
	h.RegisterRoutes(router)
	return router, mine, other, token
}

func getWallet(router http.Handler, tenant, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/v1/workspaces/"+tenant+"/wallet", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestWalletRouteReturnsBalancesOfTheCallersWorkspace(t *testing.T) {
	exp := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	reader := &fakeWallet{view: domain.WalletView{
		LiveMinutes: domain.WalletKindView{Remaining: 90, NearestExpiresAt: &exp, Lots: []domain.WalletLotView{{Remaining: 90, ExpiresAt: &exp}}},
		PhotoUnits:  domain.WalletKindView{Remaining: 3, Lots: []domain.WalletLotView{{Remaining: 3}}},
		VideoUnits:  domain.WalletKindView{Lots: []domain.WalletLotView{}},
	}}
	router, mine, other, token := walletRouter(t, reader)
	rec := getWallet(router, mine, token)
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if reader.tenant != mine {
		t.Fatalf("read tenant %q", reader.tenant)
	}
	var body struct {
		Success bool `json:"success"`
		Data    map[string]struct {
			Remaining        int64      `json:"remaining"`
			NearestExpiresAt *time.Time `json:"nearest_expires_at"`
			Lots             []struct {
				Remaining int64      `json:"remaining"`
				ExpiresAt *time.Time `json:"expires_at"`
			} `json:"lots"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Success || body.Data["live_minutes"].Remaining != 90 || !body.Data["live_minutes"].NearestExpiresAt.Equal(exp) ||
		body.Data["photo_units"].Remaining != 3 || body.Data["photo_units"].NearestExpiresAt != nil || len(body.Data["video_units"].Lots) != 0 || len(body.Data) != 3 {
		t.Fatalf("%s", rec.Body.String())
	}
	raw := strings.ToLower(rec.Body.String())
	for _, banned := range []string{"credit", `"id"`, "ledger", "grant", "tenant"} {
		if strings.Contains(raw, banned) {
			t.Errorf("response leaks %q: %s", banned, raw)
		}
	}
	reader.tenant = ""
	if rec := getWallet(router, other, token); rec.Code != 403 {
		t.Errorf("other workspace: %d", rec.Code)
	}
	if rec := getWallet(router, mine, ""); rec.Code != 401 {
		t.Errorf("unauthenticated: %d", rec.Code)
	}
	if reader.tenant != "" {
		t.Errorf("rejected requests must never reach the reader (read %q)", reader.tenant)
	}
}

func TestWalletRouteFailsClosedWhenUsageIsUnreachable(t *testing.T) {
	for name, reader := range map[string]domain.WalletReader{
		"usage error":   &fakeWallet{err: domain.ErrUnitsUnavailable},
		"other error":   &fakeWallet{err: context.DeadlineExceeded},
		"not installed": nil,
	} {
		router, mine, _, token := walletRouter(t, reader)
		rec := getWallet(router, mine, token)
		if rec.Code != 503 || !strings.Contains(rec.Body.String(), "WALLET_UNAVAILABLE") || strings.Contains(rec.Body.String(), "remaining") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}
