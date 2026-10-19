package main

import (
	"testing"
	"time"
)

// F3: evidence equality (0 == 0) does not support a positive active count.
// Explicit times keep this regression independent of the machine clock.
func TestMVPM3ReviewerFixActiveZeroEvidence(t *testing.T) {
	observed := time.Date(2026, 10, 17, 17, 0, 30, 0, time.UTC)
	snapshot := observed.Add(-10 * time.Second)
	for _, tc := range []struct {
		surface, source, population string
		ttl                         int64
	}{
		{"website", "consented_website_heartbeat", "consented_visitor_ids", 300},
		{"website", "consented_website_heartbeat", "consented_visitor_ids", 1800},
		{"studio", "consented_studio_heartbeat", "consented_workspace_user_pairs", 120},
	} {
		for _, value := range []float64{1, 0} {
			name := tc.surface + "/" + time.Duration(tc.ttl*int64(time.Second)).String()
			if value == 0 {
				name += "/truthful_zero"
			} else {
				name += "/unsupported_positive"
			}
			t.Run(name, func(t *testing.T) {
				covered, total, freshness := uint64(0), uint64(0), int64(0)
				metric := AnalyticsMetric{
					Availability: "available", Value: &value, Source: tc.source, Population: tc.population,
					WindowSeconds: &tc.ttl, SourceFreshnessSeconds: &freshness,
					CoveredSessions: &covered, TotalSessions: &total,
				}
				err := validateActive(metric, tc.surface, tc.ttl, snapshot, observed)
				if value > 0 && err == nil {
					t.Fatal("positive active count accepted with zero covered/total sessions")
				}
				if value == 0 && err != nil {
					t.Fatalf("truthful numeric zero with complete fresh zero evidence rejected: %v", err)
				}
			})
		}
	}
}
