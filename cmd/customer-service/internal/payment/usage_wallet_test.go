package payment

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func TestWalletCallsMapUsageServiceAnswers(t *testing.T) {
	var gotPath, gotSecret string
	var gotBody map[string]any
	status, code := 200, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotSecret = r.URL.Path, r.Header.Get("X-Livento-Internal-Secret")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"success":false,"error":{"code":"` + code + `"}}`))
	}))
	defer srv.Close()
	c := NewUsageCreditClient(srv.URL, "internal-secret", time.Second)
	ctx := context.Background()
	if err := c.ConsumeWallet(ctx, "video", "tenant", 15, "media-order:1", "customer:u", "media order"); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/internal/v1/unit-wallet/consumptions" || gotSecret != "internal-secret" || gotBody["request_key"] != "media-order:1" || gotBody["amount"] != float64(15) || gotBody["unit_kind"] != "video" {
		t.Fatalf("%s %v", gotPath, gotBody)
	}
	if err := c.RefundWallet(ctx, "video", "tenant", "media-order:1", 15, "media-order-refund:1", "system", "why"); err != nil || gotPath != "/internal/v1/unit-wallet/refunds" || gotBody["consume_key"] != "media-order:1" || gotBody["fence_if_missing"] != true || gotBody["unit_kind"] != "video" {
		t.Fatalf("%v %s %v", err, gotPath, gotBody)
	}
	for wantErr, answer := range map[error][2]any{
		domain.ErrUnitsInsufficient:   {409, "UNIT_WALLET_INSUFFICIENT"},
		domain.ErrIdempotencyConflict: {409, "UNIT_WALLET_KEY_CONFLICT"},
		domain.ErrUnitsFenced:         {409, "UNIT_CONSUMPTION_FENCED"},
		domain.ErrNotFound:            {404, "UNIT_WALLET_CONSUMPTION_NOT_FOUND"},
		domain.ErrUnitsUnavailable:    {500, "UNIT_WALLET_INTERNAL_ERROR"},
	} {
		status, code = answer[0].(int), answer[1].(string)
		if err := c.ConsumeWallet(ctx, "photo", "tenant", 1, "k", "a", "r"); !errors.Is(err, wantErr) {
			t.Errorf("%s: got %v", code, err)
		}
	}
	if err := NewUsageCreditClient("", "", time.Second).ConsumeWallet(ctx, "photo", "t", 1, "k", "a", "r"); !errors.Is(err, domain.ErrUnitsUnavailable) {
		t.Errorf("unconfigured client: %v", err)
	}
}
