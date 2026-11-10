package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type handlerOption func(*handler)

func withAnalytics(reader analyticsReader) handlerOption {
	return func(h *handler) { h.analytics = reader }
}

type analyticsBrowserQuery struct {
	From, To time.Time
	Bucket   string
}

func parseAnalyticsBrowserQuery(values url.Values, now time.Time) (analyticsBrowserQuery, error) {
	q := analyticsBrowserQuery{To: now.UTC(), Bucket: "day"}
	for key, entries := range values {
		if len(entries) != 1 || strings.TrimSpace(entries[0]) == "" {
			return q, errors.New("invalid analytics query")
		}
		switch key {
		case "from", "to", "bucket":
		default:
			return q, errors.New("invalid analytics query")
		}
	}
	var err error
	if raw := values.Get("to"); raw != "" {
		q.To, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, err
		}
	}
	q.From = q.To.Add(-7 * 24 * time.Hour)
	if raw := values.Get("from"); raw != "" {
		q.From, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, err
		}
	}
	if raw := values.Get("bucket"); raw != "" {
		q.Bucket = strings.ToLower(raw)
	}
	// Check the original timestamp before database precision truncation so a
	// request beyond the allowance cannot round down into the accepted window.
	if q.To.After(now.UTC().Add(time.Minute)) {
		return q, errors.New("analytics query exceeds bounds")
	}
	q.From, q.To = q.From.UTC().Truncate(time.Microsecond), q.To.UTC().Truncate(time.Microsecond)
	if !validAnalyticsWindow(q.From, q.To) || !validAnalyticsBucket(q.Bucket) || q.To.After(now.UTC().Add(time.Minute)) {
		return q, errors.New("analytics query exceeds bounds")
	}
	return q, nil
}

func isAnalyticsRoute(route string) bool {
	switch route {
	case "analytics-web", "analytics-studio", "analytics-realtime", "analytics-geography", "data-quality":
		return true
	default:
		return false
	}
}

func (h *handler) serveAnalytics(w http.ResponseWriter, r *http.Request, subject, route string, now time.Time) {
	var aq analyticsBrowserQuery
	var auditQuery *query
	if route == "analytics-realtime" {
		if r.URL.RawQuery != "" {
			if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
				writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
				return
			}
			writeError(w, http.StatusBadRequest, "PLATFORM_ADMIN_INVALID_QUERY")
			return
		}
	} else {
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
				writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
				return
			}
			writeError(w, http.StatusBadRequest, "PLATFORM_ADMIN_INVALID_QUERY")
			return
		}
		parsed, err := parseAnalyticsBrowserQuery(values, now)
		if err != nil {
			if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
				writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
				return
			}
			writeError(w, http.StatusBadRequest, "PLATFORM_ADMIN_INVALID_QUERY")
			return
		}
		aq = parsed
		// The append-only audit schema requires a bounded page scope when a window
		// is present. Analytics responses are single bounded aggregate documents.
		auditQuery = &query{From: aq.From, To: aq.To, Limit: 1, Offset: 0}
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "allowed", Query: auditQuery}); err != nil {
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if h.analytics == nil {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "unavailable", Query: auditQuery})
		if route == "data-quality" {
			writeJSON(w, http.StatusOK, h.foundationQuality(AnalyticsDataQualityReport{}, aq, now, false))
			return
		}
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_ANALYTICS_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	var result any
	var err error
	switch route {
	case "analytics-web":
		var report AnalyticsSurfaceReport
		report, err = h.analytics.Surface(ctx, "web", aq.From, aq.To, aq.Bucket)
		if err == nil && (report.TimeZone != businessTimeZone || report.Summary.Population != analyticsPopulation("website")) {
			err = errAnalyticsUnavailable
		}
		result = report
	case "analytics-studio":
		var report AnalyticsSurfaceReport
		report, err = h.analytics.Surface(ctx, "studio", aq.From, aq.To, aq.Bucket)
		if err == nil && (report.TimeZone != businessTimeZone || report.Summary.Population != analyticsPopulation("studio")) {
			err = errAnalyticsUnavailable
		}
		result = report
	case "analytics-realtime":
		var report AnalyticsRealtimeReport
		report, err = h.analytics.Realtime(ctx)
		if err == nil && report.StudioPopulation != analyticsPopulation("studio") {
			err = errAnalyticsUnavailable
		}
		result = report
	case "analytics-geography":
		result, err = h.analytics.Geography(ctx, aq.From, aq.To, aq.Bucket)
	case "data-quality":
		var quality AnalyticsDataQualityReport
		quality, err = h.analytics.DataQuality(ctx, aq.From, aq.To, aq.Bucket)
		result = h.foundationQuality(quality, aq, now, err == nil)
	default:
		err = errAnalyticsUnavailable
	}
	if err != nil {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "unavailable", Query: auditQuery})
		if route == "data-quality" {
			writeJSON(w, http.StatusOK, result)
			return
		}
		if errors.Is(err, errAnalyticsNotEnabled) && (route == "analytics-studio" || route == "analytics-realtime" || route == "analytics-geography") {
			writeError(w, http.StatusNotFound, "PLATFORM_ADMIN_ANALYTICS_NOT_ENABLED")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_ANALYTICS_UNAVAILABLE")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *handler) enrichUsersWithAnalytics(ctx context.Context, users *AdminUsersResult, q businessQuery) {
	if h.analytics == nil || users == nil || len(users.Items) == 0 {
		return
	}
	ids := make([]string, 0, len(users.Items))
	for _, user := range users.Items {
		ids = append(ids, user.ID)
	}
	report, err := h.analytics.UserActivity(ctx, ids, q.From, q.To)
	if err != nil || report.Availability != "available" {
		for i := range users.Items {
			users.Items[i].LastActivity = adminTimestampValue{Availability: "unknown", Reason: "analytics_unavailable"}
		}
		return
	}
	byID := make(map[string]AnalyticsUserActivity, len(report.Items))
	for _, item := range report.Items {
		byID[item.UserID] = item
	}
	for i := range users.Items {
		item, ok := byID[users.Items[i].ID]
		if !ok || item.ActiveInWindow == nil {
			users.Items[i].LastActivity = adminTimestampValue{Availability: "unknown", Reason: "analytics_incomplete"}
			continue
		}
		if item.LastActivityAt == nil {
			users.Items[i].LastActivity = adminTimestampValue{Availability: "available", Reason: "no_product_activity_in_window"}
			continue
		}
		at := item.LastActivityAt.UTC()
		users.Items[i].LastActivity = adminTimestampValue{Availability: "available", Value: &at}
	}
}
