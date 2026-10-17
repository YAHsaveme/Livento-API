package usecase

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

// Review F2: a zero-visitor denominator is unavailable, never a measured 0.
// The wire value may be JSON null/absent or an availability-aware object
// without a value; a bare numeric (including 0) is a fabricated measurement.
func m3ReviewSessionsPerVisitor(t *testing.T, report domain.WebTrafficReport) (value float64, numeric bool) {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Summary map[string]json.RawMessage `json:"summary"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	field, present := wire.Summary["average_sessions_per_visitor"]
	if !present || string(field) == "null" {
		return 0, false
	}
	if err := json.Unmarshal(field, &value); err == nil {
		return value, true
	}
	var metric struct {
		Availability string   `json:"availability"`
		Value        *float64 `json:"value"`
	}
	if err := json.Unmarshal(field, &metric); err != nil {
		t.Fatalf("unexpected average_sessions_per_visitor shape: %s", field)
	}
	if (metric.Availability == "available") != (metric.Value != nil) {
		t.Fatalf("availability/value mismatch: %s", field)
	}
	if metric.Value == nil {
		return 0, false
	}
	return *metric.Value, true
}

// Store-shaped fixture via JSON tags, so the fix may change the ratio's Go type
// (e.g. nullable) without this test prescribing it. If the new type cannot hold
// the raw ratio, the fixture falls back to counts only.
func m3ReviewStoreSummary(t *testing.T, raw string) domain.WebTrafficSummary {
	t.Helper()
	var summary domain.WebTrafficSummary
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		var counts map[string]any
		if json.Unmarshal([]byte(raw), &counts) != nil {
			t.Fatal(err)
		}
		delete(counts, "average_sessions_per_visitor")
		stripped, _ := json.Marshal(counts)
		summary = domain.WebTrafficSummary{}
		if err := json.Unmarshal(stripped, &summary); err != nil {
			t.Fatal(err)
		}
	}
	return summary
}

func TestMVPM3ReviewZeroVisitorsSessionsPerVisitorIsNotMeasuredZero(t *testing.T) {
	from := time.Date(2026, 10, 15, 17, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, store string }{
		{"empty_window", `{}`},
		// Even if a store emits a 0 (or NaN-normalized 0) ratio, no visitors means no ratio.
		{"zero_visitors_with_zero_ratio", `{"page_views":0,"sessions":0,"unique_visitors":0,"average_sessions_per_visitor":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &webTrafficRepositoryStub{report: domain.WebTrafficReport{Summary: m3ReviewStoreSummary(t, tc.store)}}
			service := NewWebTrafficService(repo, "tenant-public", "livento-web", strings.Repeat("s", 32), time.Second, nil)
			report, err := service.Report(context.Background(), "tenant-public", domain.TimeRange{From: from, To: from.Add(24 * time.Hour), Bucket: "day"})
			if err != nil {
				t.Fatal(err)
			}
			if value, numeric := m3ReviewSessionsPerVisitor(t, report); numeric {
				t.Fatalf("zero visitors serialized average_sessions_per_visitor as measured %v; want null/unavailable", value)
			}
		})
	}
}

func TestMVPM3ReviewPositiveVisitorsKeepMeasuredSessionsPerVisitor(t *testing.T) {
	from := time.Date(2026, 10, 15, 17, 0, 0, 0, time.UTC)
	repo := &webTrafficRepositoryStub{report: domain.WebTrafficReport{Summary: m3ReviewStoreSummary(t, `{"sessions":3,"unique_visitors":2,"average_sessions_per_visitor":1.5}`)}}
	service := NewWebTrafficService(repo, "tenant-public", "livento-web", strings.Repeat("s", 32), time.Second, nil)
	report, err := service.Report(context.Background(), "tenant-public", domain.TimeRange{From: from, To: from.Add(24 * time.Hour), Bucket: "day"})
	if err != nil {
		t.Fatal(err)
	}
	if value, numeric := m3ReviewSessionsPerVisitor(t, report); !numeric || value != 1.5 {
		t.Fatalf("measured sessions/visitor lost: numeric=%t value=%v", numeric, value)
	}
}
