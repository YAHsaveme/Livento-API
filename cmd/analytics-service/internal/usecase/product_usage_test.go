package usecase

import (
	"context"
	"errors"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"strings"
	"testing"
	"time"
)

type fakeProductConsent struct {
	c   domain.ProductConsent
	err error
}

func (f *fakeProductConsent) Consent(context.Context, string) (domain.ProductConsent, error) {
	return f.c, f.err
}
func (f *fakeProductConsent) SetConsent(_ context.Context, _ string, status, version string) (domain.ProductConsent, error) {
	at := time.Now().Add(-time.Second)
	f.c = domain.ProductConsent{Status: status, PolicyVersion: version, UpdatedAt: &at}
	return f.c, f.err
}
func (f *fakeProductConsent) WithGranted(_ context.Context, _ string, write func(time.Time) error) error {
	if f.err != nil {
		return f.err
	}
	if f.c.Status != "granted" {
		return domain.ErrProductConsentRequired
	}
	return write(*f.c.UpdatedAt)
}

type fakeProductEvents struct {
	events []domain.ProductUsageEvent
	calls  int
	err    error
}

func (f *fakeProductEvents) WriteProductUsage(_ context.Context, e []domain.ProductUsageEvent) error {
	f.calls++
	f.events = append(f.events, e...)
	return f.err
}
func (f *fakeProductEvents) ProductUsageReport(context.Context, domain.TimeRange, time.Time) (domain.ProductUsageStats, error) {
	return domain.ProductUsageStats{}, f.err
}

const productUser = "11111111-1111-4111-8111-111111111111"
const productTenant = "22222222-2222-4222-8222-222222222222"

func goodProductBatch(now time.Time) domain.ProductUsageBatch {
	return domain.ProductUsageBatch{Events: []domain.ProductUsageInput{{EventID: "33333333-3333-4333-8333-333333333333", SessionID: "44444444-4444-4444-8444-444444444444", EventType: "activity_heartbeat", RouteKey: "live-studio", DeviceClass: "desktop", OccurredAt: now}}}
}
func TestProductUsageValidationRejectsUnsafeSchema(t *testing.T) {
	now := time.Now().UTC()
	if err := ValidateProductUsage(goodProductBatch(now), now); err != nil {
		t.Fatal(err)
	}
	cases := []func(*domain.ProductUsageInput){func(e *domain.ProductUsageInput) { e.EventType = "free_text" }, func(e *domain.ProductUsageInput) { e.RouteKey = "/customer?email=a@b" }, func(e *domain.ProductUsageInput) { e.FeatureKey = "email=a@b" }, func(e *domain.ProductUsageInput) { e.EventType = "feature_use" }, func(e *domain.ProductUsageInput) { e.SessionID = strings.Repeat("x", 500) }, func(e *domain.ProductUsageInput) { e.EventID = "" }, func(e *domain.ProductUsageInput) { e.DeviceClass = "raw user agent" }, func(e *domain.ProductUsageInput) { e.OccurredAt = now.Add(2 * time.Minute) }, func(e *domain.ProductUsageInput) { e.OccurredAt = now.Add(-25 * time.Hour) }}
	for i, mutate := range cases {
		b := goodProductBatch(now)
		mutate(&b.Events[0])
		if !errors.Is(ValidateProductUsage(b, now), domain.ErrInvalidProductUsage) {
			t.Fatalf("case %d accepted", i)
		}
	}
	for _, n := range []int{0, 21} {
		b := goodProductBatch(now)
		for len(b.Events) < n {
			b.Events = append(b.Events, b.Events[0])
		}
		b.Events = b.Events[:n]
		if ValidateProductUsage(b, now) == nil {
			t.Fatalf("batch %d accepted", n)
		}
	}
}
func TestProductUsageConsentWithdrawalDedupAndHashing(t *testing.T) {
	now := time.Now().UTC()
	c := &fakeProductConsent{}
	e := &fakeProductEvents{}
	s := NewProductUsageService(c, e, strings.Repeat("s", 32), 7)
	s.now = func() time.Time { return now }
	b := goodProductBatch(now)
	if _, err := s.Collect(context.Background(), productUser, productTenant, b); !errors.Is(err, domain.ErrProductConsentRequired) || e.calls != 0 {
		t.Fatalf("without consent: %v", err)
	}
	if _, err := s.SetConsent(context.Background(), productUser, "granted", ""); err != nil {
		t.Fatal(err)
	}
	b.Events = append(b.Events, b.Events[0])
	n, err := s.Collect(context.Background(), productUser, productTenant, b)
	if err != nil || n != 1 || len(e.events) != 1 {
		t.Fatalf("dedup %d %v", n, err)
	}
	stored := e.events[0]
	if len(stored.UserHash) != 64 || stored.UserHash == productUser || stored.SessionHash == b.Events[0].SessionID || stored.ExpiresAt.Sub(stored.OccurredAt) != 7*24*time.Hour {
		t.Fatalf("unsafe stored event: %+v", stored)
	}
	if s.hash("user", productUser) == s.hash("session", productUser) || s.hash("user", productUser) == NewProductUsageService(c, e, strings.Repeat("t", 32), 7).hash("user", productUser) {
		t.Fatal("hash domain/salt separation missing")
	}
	b.Events[1].RouteKey = "products"
	if _, err = s.Collect(context.Background(), productUser, productTenant, b); !errors.Is(err, domain.ErrInvalidProductUsage) {
		t.Fatal("conflicting duplicate accepted")
	}
	_, _ = s.SetConsent(context.Background(), productUser, "denied", "")
	if _, err = s.Collect(context.Background(), productUser, productTenant, goodProductBatch(now)); !errors.Is(err, domain.ErrProductConsentRequired) || e.calls != 1 {
		t.Fatal("write after withdrawal")
	}
	for _, input := range [][2]string{{"unset", "1"}, {"granted", "2"}, {"", ""}} {
		if _, err = s.SetConsent(context.Background(), productUser, input[0], input[1]); err == nil {
			t.Fatal("invalid consent accepted")
		}
	}
	c.err = errors.New("unavailable")
	if _, err = s.Collect(context.Background(), productUser, productTenant, goodProductBatch(now)); err == nil {
		t.Fatal("storage failure open")
	}
}
func TestProductUsageRejectsEventsBeforeGrant(t *testing.T) {
	now := time.Now().UTC()
	grant := now
	c := &fakeProductConsent{c: domain.ProductConsent{Status: "granted", UpdatedAt: &grant}}
	e := &fakeProductEvents{}
	s := NewProductUsageService(c, e, strings.Repeat("s", 32), 90)
	b := goodProductBatch(now.Add(-time.Second))
	if _, err := s.Collect(context.Background(), productUser, productTenant, b); !errors.Is(err, domain.ErrProductConsentRequired) || e.calls != 0 {
		t.Fatal("pre-consent event recorded")
	}
}
