package usecase

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

type webTrafficRepositoryStub struct {
	events []domain.WebTrafficEvent
	report domain.WebTrafficReport
}

func (r *webTrafficRepositoryStub) WriteWebTrafficEvents(_ context.Context, events []domain.WebTrafficEvent) error {
	r.events = append(r.events, events...)
	return nil
}

func (r *webTrafficRepositoryStub) WebTrafficReport(context.Context, string, string, domain.TimeRange) (domain.WebTrafficReport, error) {
	return r.report, nil
}

func TestWebTrafficCollectHashesVisitorAndDeduplicatesBatch(t *testing.T) {
	now := time.Date(2026, 8, 31, 9, 0, 0, 0, time.UTC)
	repository := &webTrafficRepositoryStub{}
	service := NewWebTrafficService(repository, "tenant-public", "livento-web", strings.Repeat("s", 32), time.Second, func() time.Time { return now })
	event := domain.WebTrafficInputEvent{
		EventID: "8ad6815c-0b54-4aa8-96c8-8c7896fbce60", EventType: "page_view",
		SessionID: "69add858-13ec-43bb-8c3c-ae056a79d590", Path: "/san-pham",
		DeviceClass: "desktop", OccurredAt: now.Add(-time.Second),
	}

	accepted, err := service.Collect(context.Background(), "raw-visitor-token", domain.WebTrafficBatch{Events: []domain.WebTrafficInputEvent{event, event}})
	if err != nil {
		t.Fatal(err)
	}
	if accepted != 1 || len(repository.events) != 1 {
		t.Fatalf("accepted=%d stored=%d", accepted, len(repository.events))
	}
	stored := repository.events[0]
	if stored.VisitorIDHash == "raw-visitor-token" || len(stored.VisitorIDHash) != 64 {
		t.Fatalf("visitor hash was not pseudonymized: %q", stored.VisitorIDHash)
	}
	if stored.Path != "/san-pham" || stored.TenantID != "tenant-public" || stored.SiteID != "livento-web" {
		t.Fatalf("stored event = %#v", stored)
	}
}

func TestWebTrafficCollectRejectsSensitiveOrUnboundedDimensions(t *testing.T) {
	now := time.Date(2026, 8, 31, 9, 0, 0, 0, time.UTC)
	service := NewWebTrafficService(&webTrafficRepositoryStub{}, "tenant-public", "livento-web", strings.Repeat("s", 32), time.Second, func() time.Time { return now })
	base := domain.WebTrafficInputEvent{
		EventID: "8ad6815c-0b54-4aa8-96c8-8c7896fbce60", EventType: "click",
		SessionID: "69add858-13ec-43bb-8c3c-ae056a79d590", Path: "/lien-he",
		TargetKey: "cta:contact", DeviceClass: "mobile", OccurredAt: now,
	}
	cases := []domain.WebTrafficInputEvent{
		func() domain.WebTrafficInputEvent {
			value := base
			value.Path = "/lien-he?email=customer@example.com"
			return value
		}(),
		func() domain.WebTrafficInputEvent {
			value := base
			value.TargetKey = "Nội dung nút không được gửi"
			return value
		}(),
		func() domain.WebTrafficInputEvent {
			value := base
			value.OccurredAt = now.Add(-25 * time.Hour)
			return value
		}(),
	}
	for index, event := range cases {
		if _, err := service.Collect(context.Background(), "visitor", domain.WebTrafficBatch{Events: []domain.WebTrafficInputEvent{event}}); err == nil {
			t.Fatalf("case %d: expected validation error", index)
		}
	}
}

func TestWebTrafficReportReturnsFiniteMetricsAndStableEmptyArrays(t *testing.T) {
	now := time.Date(2026, 8, 31, 9, 0, 0, 0, time.UTC)
	repository := &webTrafficRepositoryStub{report: domain.WebTrafficReport{
		Summary: domain.WebTrafficSummary{AverageViewsPerSession: math.Inf(1), EngagementRate: math.NaN()},
	}}
	service := NewWebTrafficService(repository, "tenant-public", "livento-web", strings.Repeat("s", 32), time.Second, func() time.Time { return now })
	period := domain.TimeRange{From: now.Add(-7 * 24 * time.Hour), To: now}

	report, err := service.Report(context.Background(), "tenant-public", period)
	if err != nil {
		t.Fatal(err)
	}
	if report.Source != "first_party_consent" || report.Summary.AverageViewsPerSession != 0 || report.Summary.EngagementRate != 0 {
		t.Fatalf("report = %#v", report)
	}
	if report.Points == nil || report.TopPages == nil || report.TopTargets == nil || report.Frequency == nil {
		t.Fatal("empty report collections must serialize as []")
	}
}

func (*webTrafficRepositoryStub) WebTrafficQuality(context.Context, string, string, domain.TimeRange) (domain.WebTrafficQuality, error) {
	return domain.WebTrafficQuality{}, nil
}
