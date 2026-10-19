package main

import (
	"testing"
	"time"
)

// F4: the smallest intended seam adds observation time to the existing helper:
// validateEngagement(summary AnalyticsSummary, observed time.Time) error.
// This deliberately does not compile until production gains that seam. Summary.Now
// is the producer snapshot; a claimed source freshness of zero cannot reset its age.
func TestMVPM3ReviewerFixEngagementSnapshotFreshness(t *testing.T) {
	observed := time.Date(2026, 10, 17, 17, 0, 30, 0, time.UTC)
	for _, surface := range []string{"website", "studio"} {
		for _, tc := range []struct {
			name      string
			snapshot  time.Time
			freshness int64
			wantErr   bool
		}{
			{"one_hour_old_claiming_zero_freshness", observed.Add(-time.Hour), 0, true},
			{"future_claiming_zero_freshness", observed.Add(time.Minute), 0, true},
			{"fresh_complete_bounded_evidence", observed.Add(-10 * time.Second), 0, false},
			{"freshness_limit_exclusive", observed.Add(-60 * time.Second), 0, true},
			{"combined_age_at_limit", observed.Add(-45 * time.Second), 15, true},
			{"combined_age_below_limit", observed.Add(-45 * time.Second), 14, false},
		} {
			t.Run(surface+"/"+tc.name, func(t *testing.T) {
				// Same fixed measured window and complete evidence in every case;
				// only the producer snapshot changes relative to observation time.
				from, to := observed.Add(-2*time.Hour), observed.Add(-time.Hour)
				window, freshness, capSeconds := int64(3600), tc.freshness, int64(45)
				covered, total, seconds, sessions := uint64(2), uint64(2), float64(30), float64(2)
				source, population := "consented_visible_heartbeats", "seconds/covered_website_session"
				if surface == "studio" {
					source, population = "consented_studio_visible_heartbeats", "seconds/covered_studio_session"
				}
				summary := AnalyticsSummary{
					Surface: surface, Population: analyticsPopulation(surface), From: from, To: to, Now: tc.snapshot,
					Sessions: AnalyticsMetric{Availability: "available", Value: &sessions},
					AverageEngagedSeconds: AnalyticsMetric{
						Availability: "available", Value: &seconds, Source: source, Population: population,
						WindowSeconds: &window, SourceFreshnessSeconds: &freshness,
						CoveredSessions: &covered, TotalSessions: &total, IntervalCapSeconds: &capSeconds,
					},
				}
				err := validateEngagement(summary, observed)
				if tc.wantErr && err == nil {
					t.Fatal("numeric engagement accepted an old/future snapshot despite zero claimed source freshness")
				}
				if !tc.wantErr && err != nil {
					t.Fatalf("fresh complete bounded engagement evidence rejected: %v", err)
				}
			})
		}
	}
}
