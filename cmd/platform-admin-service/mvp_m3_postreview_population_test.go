package main

import (
	"context"
	"testing"
	"time"
)

// Cross the HTTP/JSON client seam: summary metadata cannot repair a metric
// tagged with a different identity unit. Untagged legacy metrics inherit the
// established field semantics; explicitly supplied metadata must agree.
func TestMVPM3PostreviewWebsiteMetricPopulations(t *testing.T) {
	from := time.Date(2026, 10, 15, 17, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	for _, field := range []string{"users", "sessions", "sessions_per_user", "dau", "wau", "mau"} {
		for _, population := range []string{"", "canonical", "consented_workspace_user_pairs", "accounts", "website_sessions", "consented_visitor_ids"} {
			t.Run(field+"/"+population, func(t *testing.T) {
				summary := m3Summary("website", from, to)
				metric := map[string]*AnalyticsMetric{
					"users": &summary.Users, "sessions": &summary.Sessions, "sessions_per_user": &summary.SessionsPerUser,
					"dau": &summary.DAU, "wau": &summary.WAU, "mau": &summary.MAU,
				}[field]
				wantPopulation := "consented_visitor_ids"
				if field == "sessions" {
					wantPopulation = "website_sessions"
				} else if field == "sessions_per_user" {
					wantPopulation = "sessions/consented_visitor_id"
				}
				if population == "canonical" {
					population = wantPopulation
				}
				*metric = m3Number(2)
				metric.Population = population
				report := AnalyticsSurfaceReport{TimeZone: businessTimeZone, Bucket: "day", Summary: summary,
					Series: AnalyticsSeries{Availability: "available", Bucket: "day", Points: []AnalyticsPoint{}}}
				_, err := m3SurfaceClient(t, report).Surface(context.Background(), "web", from, to, "day")
				wantAccepted := population == "" || population == wantPopulation
				if (err == nil) != wantAccepted {
					t.Fatalf("metric %s population %q accepted=%v, want %v", field, population, err == nil, wantAccepted)
				}
			})
		}
	}
}

func TestMVPM3PostreviewValidSurfacePopulationsAndUnavailable(t *testing.T) {
	from := time.Date(2026, 10, 15, 17, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	for _, surface := range []string{"website", "studio"} {
		summary := m3Summary(surface, from, to)
		summary.Users.Population = summary.Population
		if surface == "website" {
			summary.Sessions.Population = "website_sessions"
			summary.SessionsPerUser.Population = "sessions/consented_visitor_id"
		}
		if err := validateSummary(summary, surface, from, to); err != nil {
			t.Fatalf("valid %s populations/unavailable calendar metrics rejected: %v", surface, err)
		}
		wireSurface := surface
		if surface == "website" {
			wireSurface = "web"
		}
		report := AnalyticsSurfaceReport{TimeZone: businessTimeZone, Bucket: "day", Summary: summary,
			Series: AnalyticsSeries{Availability: "available", Bucket: "day", Points: []AnalyticsPoint{}}}
		if _, err := m3SurfaceClient(t, report).Surface(context.Background(), wireSurface, from, to, "day"); err != nil {
			t.Fatalf("valid %s wire payload rejected: %v", surface, err)
		}
	}
}
