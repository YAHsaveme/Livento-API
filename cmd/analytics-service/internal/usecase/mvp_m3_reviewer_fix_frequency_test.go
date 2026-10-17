package usecase

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

// F2: assert the public JSON representation, allowing a nullable scalar, an
// unavailable metric, or omission. No particular Go field type is prescribed.
func TestMVPM3ReviewerFixEmptyVisitorFrequencyIsUnavailable(t *testing.T) {
	now := time.Date(2026, 10, 17, 17, 0, 0, 0, time.UTC)
	repo := &webTrafficRepositoryStub{report: domain.WebTrafficReport{}}
	service := NewWebTrafficService(repo, "tenant-public", "livento-web", strings.Repeat("s", 32), time.Second, func() time.Time { return now })
	report, err := service.Report(context.Background(), "tenant-public", domain.TimeRange{From: now.Add(-24 * time.Hour), To: now, Bucket: "day"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Summary map[string]any `json:"summary"`
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatal(err)
	}
	value := wire.Summary["average_sessions_per_visitor"]
	if metric, ok := value.(map[string]any); ok {
		if metric["value"] != nil || metric["availability"] == "available" {
			t.Fatalf("zero denominator advertised a measurement: %s", body)
		}
	} else if value != nil {
		t.Fatalf("zero denominator must be null/unavailable, got %v: %s", value, body)
	}
}
