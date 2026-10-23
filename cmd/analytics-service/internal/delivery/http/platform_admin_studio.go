package httpdelivery

import (
	"context"
	"math"
	"net/http"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

const studioPopulation = "consented_workspace_user_pairs"

func (h *Handler) studioSummary(s domain.ProductUsageStats, p domain.TimeRange, now time.Time, c domain.ProductConsentCoverage) domain.AnalyticsSummary {
	unknown := func(reason string) domain.AnalyticsMetric {
		return domain.AnalyticsMetric{Availability: "unknown", Reason: reason, ConsentCoverage: &c}
	}
	count := func(v uint64) domain.AnalyticsMetric {
		n := float64(v)
		return domain.AnalyticsMetric{Availability: "available", Value: &n, Source: "consented_studio_heartbeat", Population: studioPopulation, ConsentCoverage: &c}
	}
	measured := func(v uint64) domain.AnalyticsMetric {
		if s.Events == 0 && v == 0 {
			return unknown("no_data")
		}
		return count(v)
	}
	active := func(v, sessions, total uint64, seconds int64) domain.AnalyticsMetric {
		if sessions != total {
			return unknown("heartbeat_session_coverage_incomplete")
		}
		m := count(v)
		fresh := int64(0)
		m.WindowSeconds = &seconds
		m.SourceFreshnessSeconds = &fresh
		m.CoveredSessions = &sessions
		m.TotalSessions = &total
		return m
	}
	// Source freshness describes the completed query, not the age of the last
	// user's heartbeat: an empty, successfully queried active window is zero.
	sum := domain.AnalyticsSummary{Surface: "studio", Population: studioPopulation, From: p.From, To: p.To, Now: now,
		Users: measured(s.Users), Sessions: measured(s.Sessions), DAU: measured(s.DAU), WAU: measured(s.WAU), MAU: measured(s.MAU),
		ActiveNow: active(s.ActiveNow, s.Sessions2m, s.TotalSessions2m, 120), Active30m: active(s.Active30m, s.Sessions30m, s.TotalSessions30m, 1800),
		SessionsPerUser: unknown("no_active_user_denominator"), AverageEngagedSeconds: unknown("heartbeat_session_coverage_incomplete"),
		RetentionD7: domain.AnalyticsRetention{Availability: "unavailable", Reason: "retention_cohort_source_missing"},
	}
	sum.Sessions.Source = "consented_studio_events"
	sum.Sessions.Population = "studio_sessions"
	if s.Events == 0 && s.TotalSessions2m == 0 {
		sum.ActiveNow = unknown("no_data")
	}
	if s.Events == 0 && s.TotalSessions30m == 0 {
		sum.Active30m = unknown("no_data")
	}
	if s.Users > 0 {
		n := float64(s.Sessions) / float64(s.Users)
		m := count(0)
		m.Value = &n
		m.Population = "sessions/consented_workspace_user_pair"
		sum.SessionsPerUser = m
	}
	if s.Sessions > 0 && s.CoveredSessions == s.Sessions && p.To.Sub(p.From)%time.Second == 0 {
		n := s.EngagedSeconds / float64(s.Sessions)
		window := int64(p.To.Sub(p.From).Seconds())
		cap := int64(45)
		fresh := int64(0)
		sum.AverageEngagedSeconds = domain.AnalyticsMetric{Availability: "available", Value: &n, Source: "consented_studio_visible_heartbeats", Population: "seconds/covered_studio_session", WindowSeconds: &window, IntervalCapSeconds: &cap, SourceFreshnessSeconds: &fresh, CoveredSessions: &s.CoveredSessions, TotalSessions: &s.Sessions, ConsentCoverage: &c}
	}
	ranking := func(items []domain.ProductUsageBreakdown) domain.AnalyticsRanking {
		r := domain.AnalyticsRanking{Availability: "available", Items: []domain.AnalyticsBreakdown{}, ConsentCoverage: &c}
		if len(items) == 0 {
			r.Availability = "unknown"
			r.Reason = "no_data"
		}
		for _, i := range items {
			r.Items = append(r.Items, domain.AnalyticsBreakdown{Key: i.Key, Events: i.Events})
		}
		return r
	}
	sum.TopRoutes = ranking(s.Routes)
	sum.TopFeatures = ranking(s.Features)
	shops := measured(s.ActiveWorkspaces)
	shops.Population = "consented_active_workspaces"
	sum.ActiveWorkspaces = &shops
	project := measured(s.Projects)
	project.Source = "consented_studio_feature_events"
	project.Population = "feature_events"
	prepare := measured(s.LivePrepare)
	prepare.Source = project.Source
	prepare.Population = project.Population
	sum.Funnel = &domain.AnalyticsProductFunnel{ProjectCreate: project, LivePrepare: prepare, LiveStarted: unknown("business_stream_source_not_joined"), LiveSucceeded: unknown("business_stream_source_not_joined")}
	return sum
}
func (h *Handler) platformAdminStudio(w http.ResponseWriter, r *http.Request) {
	if !h.productAdminEnabled(w) {
		return
	}
	q := r.URL.Query()
	if len(q) != 3 || len(q["from"]) != 1 || len(q["to"]) != 1 || len(q["bucket"]) != 1 || q.Get("from") == "" || q.Get("to") == "" {
		h.writeResult(w, nil, domain.ErrInvalidQuery)
		return
	}
	now := h.now()
	p, err := parsePeriod(r, now, min(h.maxRangeDays, 366))
	p.Bucket = q.Get("bucket")
	switch p.Bucket {
	case "day", "week", "month", "year":
	default:
		err = domain.ErrInvalidQuery
	}
	if err != nil {
		h.writeResult(w, nil, domain.ErrInvalidQuery)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.productTimeout())
	defer cancel()
	s, err := h.productUsage.Report(ctx, p, now)
	if err != nil {
		h.productResult(w, nil, err)
		return
	}
	summary := h.studioSummary(s, p, now, h.productUsage.Coverage(ctx))
	series := domain.AnalyticsSeries{Availability: "available", Bucket: p.Bucket, Points: []domain.AnalyticsPoint{}}
	if s.Events == 0 {
		series.Availability = "unknown"
		series.Reason = "no_data"
	}
	for _, v := range s.Points {
		series.Points = append(series.Points, domain.AnalyticsPoint{Timestamp: v.Timestamp, Users: v.Users, Sessions: v.Sessions, Events: v.Events})
	}
	h.stampStudioSnapshot(&summary, now)
	h.writeResult(w, domain.AnalyticsSurfaceReport{TimeZone: "Asia/Ho_Chi_Minh", Bucket: p.Bucket, Summary: summary, Series: series}, nil)
}
func (h *Handler) platformAdminRealtime(w http.ResponseWriter, r *http.Request) {
	if !h.productAdminEnabled(w) {
		return
	}
	if r.URL.RawQuery != "" {
		h.writeResult(w, nil, domain.ErrInvalidQuery)
		return
	}
	now := h.now()
	p := domain.TimeRange{From: now.Add(-30 * time.Minute), To: now, Bucket: "day"}
	ctx, cancel := context.WithTimeout(r.Context(), h.productTimeout())
	defer cancel()
	s, err := h.productUsage.Report(ctx, p, now)
	if err != nil {
		h.productResult(w, nil, err)
		return
	}
	sum := h.studioSummary(s, p, now, h.productUsage.Coverage(ctx))
	h.stampStudioSnapshot(&sum, now)
	missing := domain.AnalyticsMetric{Availability: "unknown", Reason: "website_heartbeat_source_missing"}
	h.writeResult(w, domain.AnalyticsRealtimeReport{StudioPopulation: studioPopulation, Now: sum.Now, WebsiteActive5m: missing, WebsiteActive30m: missing, StudioOnline2m: sum.ActiveNow}, nil)
}

func (h *Handler) stampStudioSnapshot(s *domain.AnalyticsSummary, queryStarted time.Time) {
	s.Now = h.now()
	freshness := int64(math.Ceil(s.Now.Sub(queryStarted).Seconds()))
	if freshness < 0 {
		freshness = 0
	}
	for _, m := range []*domain.AnalyticsMetric{&s.ActiveNow, &s.Active30m, &s.AverageEngagedSeconds} {
		if m.Availability == "available" {
			m.SourceFreshnessSeconds = &freshness
		}
	}
}
