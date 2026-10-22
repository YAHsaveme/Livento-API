package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestB6AnalyticsClientUsesDedicatedSecretTypedResponseAndNoRetry(t *testing.T) {
	secret := strings.Repeat("s", 32)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-Livento-Platform-Admin-Secret") != secret || r.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected auth headers: %#v", r.Header)
		}
		if r.URL.Path != "/internal/v1/platform-admin/analytics/web" || r.URL.Query().Get("bucket") != "day" {
			t.Fatalf("request=%s", r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"time_zone":"Asia/Ho_Chi_Minh","bucket":"day","summary":{"population":"consented_visitor_ids","surface":"website","from":"2026-10-08T00:00:00Z","to":"2026-10-09T00:00:00Z","now":"2026-10-09T00:00:00Z","users":{"availability":"available","value":2},"sessions":{"availability":"available","value":3},"sessions_per_user":{"availability":"available","value":1.5},"average_engaged_seconds":{"availability":"unknown","value":null,"reason":"producer_missing"},"active_now":{"availability":"unknown","value":null,"reason":"producer_missing"},"active_30m":{"availability":"unknown","value":null,"reason":"producer_missing"},"dau":{"availability":"unknown","value":null},"wau":{"availability":"unknown","value":null},"mau":{"availability":"unknown","value":null},"top_routes":{"availability":"available","items":[]},"top_features":{"availability":"unknown","items":null},"retention_d7":{"availability":"unknown","cohort_users":null,"returning_users":null,"rate":null}},"series":{"availability":"available","bucket":"day","points":[]}}}`))
	}))
	defer server.Close()

	client, err := newAnalyticsClient(server.URL, secret, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	transport, ok := client.http.Transport.(*http.Transport)
	if !ok || transport.Proxy != nil {
		t.Fatal("internal analytics client must bypass ambient HTTP proxies")
	}
	from := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	got, err := client.Surface(context.Background(), "web", from, to, "day")
	if err != nil || got.Bucket != "day" || got.Summary.Users.Value == nil || *got.Summary.Users.Value != 2 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}

	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "private analytics failure secret="+secret, http.StatusServiceUnavailable)
	})
	if _, err := client.Surface(context.Background(), "web", from, to, "day"); err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "private") {
		t.Fatalf("unsafe error=%v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("503 retried: calls=%d", calls.Load())
	}
}

func TestB6AnalyticsClientFailsClosedOnMalformedOrOversizedJSON(t *testing.T) {
	secret := strings.Repeat("s", 32)
	for _, body := range []string{
		`{"success":true,"data":{"unexpected":"field"}}`,
		`{"success":true,"data":{"bucket":"day"}} trailing`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
		client, err := newAnalyticsClient(server.URL, secret, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Surface(context.Background(), "web", time.Now().Add(-time.Hour), time.Now(), "day")
		server.Close()
		if err == nil {
			t.Fatalf("malformed body accepted: %s", body)
		}
	}
}

func TestB6AnalyticsClientTimeoutAndUserActivityPrivacy(t *testing.T) {
	secret := strings.Repeat("s", 32)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	var seen map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			time.Sleep(100 * time.Millisecond)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/platform-admin/analytics/studio/user-activity" {
			t.Fatalf("request=%s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&seen); err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"email", "phone", "name", "tenant_id"} {
			if _, ok := seen[forbidden]; ok {
				t.Fatalf("PII field sent: %s", forbidden)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"availability":"available","from":"2026-10-08T00:00:00Z","to":"2026-10-09T00:00:00Z","items":[{"user_id":"` + id + `","last_activity_at":"2026-10-08T12:00:00Z","active_in_window":true}]}}`))
	}))
	defer server.Close()
	client, err := newAnalyticsClient(server.URL, secret, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	got, err := client.UserActivity(context.Background(), []string{id}, from, to)
	if err != nil || got.Availability != "available" || len(got.Items) != 1 || got.Items[0].LastActivityAt == nil {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	ids := make([]string, 101)
	for i := range ids {
		ids[i] = id
	}
	if _, err := client.UserActivity(context.Background(), ids, from, to); err == nil {
		t.Fatal("101 ids accepted")
	}

	slow, err := newAnalyticsClient(server.URL+"/slow", secret, 10*time.Millisecond)
	if err == nil || slow != nil {
		t.Fatalf("base URL with path accepted: client=%v err=%v", slow, err)
	}

	var slowCalls atomic.Int32
	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slowCalls.Add(1)
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"now":"2026-10-09T00:00:00Z"}}`))
	}))
	defer slowServer.Close()
	slow, err = newAnalyticsClient(slowServer.URL, secret, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := slow.Realtime(context.Background()); err == nil {
		t.Fatal("timeout accepted")
	}
	if slowCalls.Load() != 1 {
		t.Fatalf("timeout retried: calls=%d", slowCalls.Load())
	}
}

func TestB6SurfaceAcceptsCalendarBucketLabelBeforeRangeStart(t *testing.T) {
	secret := strings.Repeat("s", 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"time_zone":"Asia/Ho_Chi_Minh","bucket":"day","summary":{"population":"consented_visitor_ids","surface":"website","from":"2026-10-08T12:00:00Z","to":"2026-10-09T12:00:00Z","now":"2026-10-09T12:00:00Z","users":{"availability":"available","value":1},"sessions":{"availability":"available","value":1},"sessions_per_user":{"availability":"available","value":1},"average_engaged_seconds":{"availability":"unknown","value":null,"reason":"producer_missing"},"active_now":{"availability":"unknown","value":null,"reason":"producer_missing"},"active_30m":{"availability":"unknown","value":null,"reason":"producer_missing"},"dau":{"availability":"unknown","value":null},"wau":{"availability":"unknown","value":null},"mau":{"availability":"unknown","value":null},"top_routes":{"availability":"available","items":[]},"top_features":{"availability":"unknown","items":null},"retention_d7":{"availability":"unknown","cohort_users":null,"returning_users":null,"rate":null}},"series":{"availability":"available","bucket":"day","points":[{"timestamp":"2026-10-07T17:00:00Z","users":1,"sessions":1,"events":1}]}}}`))
	}))
	defer server.Close()
	client, err := newAnalyticsClient(server.URL, secret, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	if _, err := client.Surface(context.Background(), "web", from, to, "day"); err != nil {
		t.Fatalf("valid calendar bucket rejected: %v", err)
	}
}

func TestB6AvailableUserActivityRequiresOneTypedItemPerRequestedID(t *testing.T) {
	secret := strings.Repeat("s", 32)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"availability":"available","from":"2026-10-08T00:00:00Z","to":"2026-10-09T00:00:00Z","items":[]}}`))
	}))
	defer server.Close()
	client, err := newAnalyticsClient(server.URL, secret, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	if _, err := client.UserActivity(context.Background(), []string{id}, from, to); err == nil {
		t.Fatal("incomplete available activity response accepted")
	}
}

func TestB6UnavailablePayloadCannotCarryMeasuredItems(t *testing.T) {
	if err := validateRanking(AnalyticsRanking{Availability: "unknown", Items: []AnalyticsBreakdown{{Key: "live-studio", Events: 1}}}, 8); err == nil {
		t.Fatal("unknown ranking with measured items accepted")
	}
	secret := strings.Repeat("s", 32)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"availability":"unknown","from":"2026-10-08T00:00:00Z","to":"2026-10-09T00:00:00Z","items":[{"user_id":"` + id + `","last_activity_at":"2026-10-08T12:00:00Z","active_in_window":true}]}}`))
	}))
	defer server.Close()
	client, err := newAnalyticsClient(server.URL, secret, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	if _, err := client.UserActivity(context.Background(), []string{id}, from, to); err == nil {
		t.Fatal("unknown user-activity report carrying measured values accepted")
	}
}

func TestB6AvailableUserActivityRejectsTimestampActiveMismatch(t *testing.T) {
	secret := strings.Repeat("s", 32)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"availability":"available","from":"2026-10-08T00:00:00Z","to":"2026-10-09T00:00:00Z","items":[{"user_id":"` + id + `","last_activity_at":"2026-10-08T12:00:00Z","active_in_window":false}]}}`))
	}))
	defer server.Close()
	client, err := newAnalyticsClient(server.URL, secret, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	if _, err := client.UserActivity(context.Background(), []string{id}, from, to); err == nil {
		t.Fatal("timestamp/active mismatch accepted")
	}
}
