package payment

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// fakeUsage answers the two internal summary routes the way usage-service does (envelope {success,data}).
func fakeUsage(t *testing.T, live, units string, liveStatus, unitStatus int) (*UsageCreditClient, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-Livento-Internal-Secret"))
		switch {
		case strings.HasSuffix(r.URL.Path, "/live-credits/tenants/t-1/summary"):
			w.WriteHeader(liveStatus)
			_, _ = w.Write([]byte(live))
		case strings.HasSuffix(r.URL.Path, "/unit-wallet/tenants/t-1/summary"):
			w.WriteHeader(unitStatus)
			_, _ = w.Write([]byte(units))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return NewUsageCreditClient(srv.URL, "s3cret", time.Second), &seen
}

func TestWalletViewReadsMinutesAndUnitsSoonestExpiryFirst(t *testing.T) {
	soon := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	late := soon.Add(240 * time.Hour)
	past := time.Now().UTC().Add(-time.Hour)
	live := `{"success":true,"data":{"balance_ms":7500000,"lots":[
	  {"id":"L1","granted_ms":9000000,"remaining_ms":6000000,"available_at":"2026-01-01T00:00:00Z","expires_at":"` + late.Format(time.RFC3339) + `"},
	  {"id":"L2","granted_ms":3000000,"remaining_ms":1500000,"available_at":"2026-01-01T00:00:00Z","expires_at":"` + soon.Format(time.RFC3339) + `"},
	  {"id":"L3","granted_ms":1000,"remaining_ms":0,"available_at":"2026-01-01T00:00:00Z","expires_at":null}]}}`
	units := `{"success":true,"data":{
	  "photo":{"balance":12,"nearest_expires_at":null,"lots":[
	    {"id":"P1","granted":10,"remaining":10,"available_at":"2026-01-01T00:00:00Z","expires_at":null},
	    {"id":"P2","granted":2,"remaining":2,"available_at":"2026-01-01T00:00:00Z","expires_at":"` + late.Format(time.RFC3339) + `"},
	    {"id":"P3","granted":5,"remaining":5,"available_at":"2026-01-01T00:00:00Z","expires_at":"` + past.Format(time.RFC3339) + `"}]},
	  "video":{"balance":0,"nearest_expires_at":null,"lots":[]}}}`
	c, seen := fakeUsage(t, live, units, 200, 200)
	got, err := c.WalletView(context.Background(), "t-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.LiveMinutes.Remaining != 125 || len(got.LiveMinutes.Lots) != 2 || got.LiveMinutes.Lots[0].Remaining != 25 || got.LiveMinutes.Lots[1].Remaining != 100 {
		t.Fatalf("live minutes: %+v", got.LiveMinutes)
	}
	if got.LiveMinutes.NearestExpiresAt == nil || !got.LiveMinutes.NearestExpiresAt.Equal(soon) {
		t.Fatalf("live nearest expiry: %v", got.LiveMinutes.NearestExpiresAt)
	}
	// expired lot is dropped, the never-expiring lot goes last, the nearest expiry is the earliest real one
	if got.PhotoUnits.Remaining != 12 || len(got.PhotoUnits.Lots) != 2 || got.PhotoUnits.Lots[0].Remaining != 2 || got.PhotoUnits.Lots[1].ExpiresAt != nil {
		t.Fatalf("photo: %+v", got.PhotoUnits)
	}
	if got.PhotoUnits.NearestExpiresAt == nil || !got.PhotoUnits.NearestExpiresAt.Equal(late) {
		t.Fatalf("photo nearest: %v", got.PhotoUnits.NearestExpiresAt)
	}
	if got.VideoUnits.Remaining != 0 || got.VideoUnits.Lots == nil || len(got.VideoUnits.Lots) != 0 || got.VideoUnits.NearestExpiresAt != nil {
		t.Fatalf("video: %+v", got.VideoUnits)
	}
	if len(*seen) != 2 || !strings.HasPrefix((*seen)[0], "GET /internal/v1/live-credits/tenants/t-1/summary s3cret") || !strings.HasPrefix((*seen)[1], "GET /internal/v1/unit-wallet/tenants/t-1/summary s3cret") {
		t.Fatalf("calls: %v", *seen)
	}
}

func TestWalletViewFailsClosed(t *testing.T) {
	okLive := `{"success":true,"data":{"balance_ms":0,"lots":[]}}`
	okUnits := `{"success":true,"data":{"photo":{"balance":0,"lots":[]},"video":{"balance":0,"lots":[]}}}`
	for name, tc := range map[string]struct {
		live, units         string
		liveCode, unitsCode int
	}{
		"live 500":           {`{"success":false}`, okUnits, 500, 200},
		"units 503":          {okLive, `{"success":false}`, 200, 503},
		"live no data":       {`{"success":true}`, okUnits, 200, 200},
		"live no balance":    {`{"success":true,"data":{"lots":[]}}`, okUnits, 200, 200},
		"units missing kind": {okLive, `{"success":true,"data":{"photo":{"balance":1,"lots":[]}}}`, 200, 200},
		"units no balance":   {okLive, `{"success":true,"data":{"photo":{"lots":[]},"video":{"balance":1,"lots":[]}}}`, 200, 200},
		"garbage":            {"not json", okUnits, 200, 200},
	} {
		c, _ := fakeUsage(t, tc.live, tc.units, tc.liveCode, tc.unitsCode)
		if _, err := c.WalletView(context.Background(), "t-1"); !errors.Is(err, domain.ErrUnitsUnavailable) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	// unreachable and unconfigured
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	if _, err := NewUsageCreditClient(url, "s", time.Second).WalletView(context.Background(), "t-1"); !errors.Is(err, domain.ErrUnitsUnavailable) {
		t.Errorf("unreachable: %v", err)
	}
	if _, err := NewUsageCreditClient("", "", time.Second).WalletView(context.Background(), "t-1"); !errors.Is(err, domain.ErrUnitsUnavailable) {
		t.Errorf("unconfigured: %v", err)
	}
}

func TestWalletViewCapsLotsAtFive(t *testing.T) {
	lot := `{"id":"x","granted":1,"remaining":1,"available_at":"2026-01-01T00:00:00Z","expires_at":null}`
	lots := strings.TrimSuffix(strings.Repeat(lot+",", 8), ",")
	c, _ := fakeUsage(t, `{"success":true,"data":{"balance_ms":0,"lots":[]}}`,
		`{"success":true,"data":{"photo":{"balance":8,"lots":[`+lots+`]},"video":{"balance":0,"lots":[]}}}`, 200, 200)
	got, err := c.WalletView(context.Background(), "t-1")
	if err != nil || len(got.PhotoUnits.Lots) != 5 || got.PhotoUnits.Remaining != 8 {
		t.Fatalf("%v %+v", err, got.PhotoUnits)
	}
}
