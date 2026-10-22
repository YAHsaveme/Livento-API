package main

import (
	"context"
	"testing"
	"time"
)

// Independent-review regressions F3/F4. Existing seams only: validateActive
// takes explicit snapshot/observed clocks; validateSummary/Surface observe the
// wall clock, so engagement cases use offsets (one hour) far from the 60s limit.

func m3ReviewInt64(v int64) *int64 { return &v }

func m3ReviewUint64(v uint64) *uint64 { return &v }

func m3ReviewActive(surface string, count float64, ttl int64, covered, total uint64) AnalyticsMetric {
	source := "consented_website_heartbeat"
	if surface == "studio" {
		source = "consented_studio_heartbeat"
	}
	m := m3Number(count)
	m.Source, m.Population = source, analyticsPopulation(surface)
	m.WindowSeconds, m.SourceFreshnessSeconds = m3ReviewInt64(ttl), m3ReviewInt64(0)
	m.CoveredSessions, m.TotalSessions = m3ReviewUint64(covered), m3ReviewUint64(total)
	return m
}

func TestMVPM3ReviewActiveCountRequiresNonZeroEvidence(t *testing.T) {
	snapshot := time.Date(2026, 10, 17, 3, 0, 0, 0, time.UTC)
	observed := snapshot.Add(5 * time.Second)
	for _, tc := range []struct {
		surface string
		ttl     int64
	}{{"website", 300}, {"website", 1800}, {"studio", 120}} {
		t.Run(tc.surface, func(t *testing.T) {
			for _, count := range []float64{1, 7} {
				if validateActive(m3ReviewActive(tc.surface, count, tc.ttl, 0, 0), tc.surface, tc.ttl, snapshot, observed) == nil {
					t.Errorf("active=%v accepted with covered_sessions=0,total_sessions=0", count)
				}
			}
			// Truthful complete zero: zero sessions observed, zero active.
			if err := validateActive(m3ReviewActive(tc.surface, 0, tc.ttl, 0, 0), tc.surface, tc.ttl, snapshot, observed); err != nil {
				t.Errorf("complete zero evidence with active=0 rejected: %v", err)
			}
			// Positive count with complete positive evidence stays accepted.
			if err := validateActive(m3ReviewActive(tc.surface, 2, tc.ttl, 4, 4), tc.surface, tc.ttl, snapshot, observed); err != nil {
				t.Errorf("complete positive evidence rejected: %v", err)
			}
			// Do not weaken active freshness while fixing evidence.
			if validateActive(m3ReviewActive(tc.surface, 0, tc.ttl, 0, 0), tc.surface, tc.ttl, snapshot, snapshot.Add(time.Hour)) == nil {
				t.Error("stale zero snapshot accepted")
			}
		})
	}
}

func m3ReviewEngagement(surface string, from, to, now time.Time, freshness int64) AnalyticsSummary {
	s := m3Summary(surface, from, to)
	s.Now = now
	source, population := "consented_visible_heartbeats", "seconds/covered_website_session"
	if surface == "studio" {
		source, population = "consented_studio_visible_heartbeats", "seconds/covered_studio_session"
	}
	m := m3Number(30)
	m.Source, m.Population = source, population
	m.WindowSeconds = m3ReviewInt64(int64(to.Sub(from).Seconds()))
	m.SourceFreshnessSeconds = m3ReviewInt64(freshness)
	m.CoveredSessions, m.TotalSessions = m3ReviewUint64(3), m3ReviewUint64(3) // matches m3Summary Sessions=3
	m.IntervalCapSeconds = m3ReviewInt64(45)
	s.AverageEngagedSeconds = m
	return s
}

func TestMVPM3ReviewEngagementFreshnessIsAgedAgainstSnapshot(t *testing.T) {
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-time.Hour)
	for _, surface := range []string{"website", "studio"} {
		t.Run(surface, func(t *testing.T) {
			for name, tc := range map[string]struct {
				now       time.Time
				freshness int64
			}{
				"one_hour_old":          {time.Now().UTC().Add(-time.Hour), 0},
				"future_snapshot":       {time.Now().UTC().Add(time.Hour), 0},
				"age_plus_source_ge_60": {time.Now().UTC().Add(-45 * time.Second), 20},
			} {
				s := m3ReviewEngagement(surface, from, to, tc.now, tc.freshness)
				if validateSummary(s, surface, from, to) == nil {
					t.Errorf("%s: numeric engagement accepted with source_freshness_seconds=%d; snapshot age ignored", name, tc.freshness)
				}
			}
			fresh := m3ReviewEngagement(surface, from, to, time.Now().UTC(), 0)
			if err := validateSummary(fresh, surface, from, to); err != nil {
				t.Errorf("fresh snapshot with complete bounded evidence rejected: %v", err)
			}
		})
	}
}

func TestMVPM3ReviewEngagementStaleSnapshotRejectedOverClientWire(t *testing.T) {
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-time.Hour)
	for name, now := range map[string]time.Time{"one_hour_old": time.Now().UTC().Add(-time.Hour), "future": time.Now().UTC().Add(time.Hour)} {
		t.Run(name, func(t *testing.T) {
			report := AnalyticsSurfaceReport{TimeZone: businessTimeZone, Bucket: "day", Summary: m3ReviewEngagement("website", from, to, now, 0),
				Series: AnalyticsSeries{Availability: "unknown", Bucket: "day"}}
			if _, err := m3SurfaceClient(t, report).Surface(context.Background(), "web", from, to, "day"); err == nil {
				t.Fatal("client accepted numeric engagement from a non-current snapshot")
			}
		})
	}
	report := AnalyticsSurfaceReport{TimeZone: businessTimeZone, Bucket: "day", Summary: m3ReviewEngagement("website", from, to, time.Now().UTC(), 0),
		Series: AnalyticsSeries{Availability: "unknown", Bucket: "day"}}
	if _, err := m3SurfaceClient(t, report).Surface(context.Background(), "web", from, to, "day"); err != nil {
		t.Fatalf("fresh engagement rejected over client wire: %v", err)
	}
}
