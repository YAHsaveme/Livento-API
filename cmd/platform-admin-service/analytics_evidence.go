package main

import (
	"math"
	"time"
	_ "time/tzdata"
)

// These are contracts for trusted internal producers, not evidence that those
// producers exist. Missing evidence must never be upgraded to a measurement.
const analyticsFreshnessLimit = 60 * time.Second

func analyticsPopulation(surface string) string {
	switch surface {
	case "website":
		return "consented_visitor_ids"
	case "studio":
		return "consented_workspace_user_pairs"
	default:
		return ""
	}
}

func analyticsBucketStart(at time.Time, bucket string) time.Time {
	loc, err := time.LoadLocation(businessTimeZone)
	if err != nil {
		return time.Time{}
	}
	at = at.In(loc)
	y, m, d := at.Date()
	switch bucket {
	case "day":
	case "week":
		d -= (int(at.Weekday()) + 6) % 7
	case "month":
		d = 1
	case "year":
		m, d = time.January, 1
	default:
		return time.Time{}
	}
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

func completeAnalyticsEvidence(m AnalyticsMetric, population, source string) bool {
	return m.Source == source && m.Population == population &&
		m.WindowSeconds != nil && *m.WindowSeconds > 0 &&
		m.SourceFreshnessSeconds != nil && *m.SourceFreshnessSeconds >= 0 && *m.SourceFreshnessSeconds < 60 &&
		m.CoveredSessions != nil && m.TotalSessions != nil && *m.CoveredSessions == *m.TotalSessions
}

func validateEngagement(s AnalyticsSummary, observed time.Time) error {
	m := s.AverageEngagedSeconds
	if m.Value == nil {
		return nil
	}
	source, population := "consented_visible_heartbeats", "seconds/covered_website_session"
	if s.Surface == "studio" {
		source, population = "consented_studio_visible_heartbeats", "seconds/covered_studio_session"
	}
	age := observed.Sub(s.Now)
	if !completeAnalyticsEvidence(m, population, source) || *m.TotalSessions == 0 ||
		s.Now.IsZero() || age < 0 || age >= analyticsFreshnessLimit ||
		age.Seconds()+float64(*m.SourceFreshnessSeconds) >= analyticsFreshnessLimit.Seconds() ||
		m.IntervalCapSeconds == nil || *m.IntervalCapSeconds <= 0 || *m.IntervalCapSeconds > 45 ||
		float64(*m.WindowSeconds) != s.To.Sub(s.From).Seconds() || *m.Value > float64(*m.WindowSeconds) {
		return errAnalyticsUnavailable
	}
	if s.Sessions.Value != nil && (*s.Sessions.Value != float64(*m.TotalSessions) || math.Trunc(*s.Sessions.Value) != *s.Sessions.Value) {
		return errAnalyticsUnavailable
	}
	return nil
}

func validateActive(m AnalyticsMetric, surface string, ttl int64, snapshot, observed time.Time) error {
	if err := validateMetric(m); err != nil {
		return err
	}
	if m.Value == nil {
		return nil
	}
	source := "consented_website_heartbeat"
	if surface == "studio" {
		source = "consented_studio_heartbeat"
	}
	age := observed.Sub(snapshot)
	if !completeAnalyticsEvidence(m, analyticsPopulation(surface), source) || *m.WindowSeconds != ttl ||
		(*m.Value > 0 && *m.TotalSessions == 0) ||
		math.Trunc(*m.Value) != *m.Value || snapshot.IsZero() || age < 0 || age >= analyticsFreshnessLimit ||
		age.Seconds()+float64(*m.SourceFreshnessSeconds) >= analyticsFreshnessLimit.Seconds() {
		return errAnalyticsUnavailable
	}
	return nil
}
