package httpdelivery

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

// RegisterPlatformAdminRoutes reuses the Platform Admin analytics client's
// service-secret convention. This guard never authorizes workspace JWT routes.
func (h *Handler) RegisterPlatformAdminRoutes(r chi.Router, secret string) {
	guard := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			provided := req.Header.Get("X-Livento-Platform-Admin-Secret")
			if len(secret) < 32 || strings.TrimSpace(secret) != secret || subtle.ConstantTimeCompare([]byte(provided), []byte(secret)) != 1 {
				writeError(w, http.StatusUnauthorized, "ANALYTICS_FORBIDDEN", "Internal authentication required")
				return
			}
			next.ServeHTTP(w, req)
		})
	}
	r.With(guard).Get("/internal/v1/platform-admin/analytics/web", h.platformAdminWeb)
	r.With(guard).Get("/internal/v1/platform-admin/analytics/data-quality", h.platformAdminDataQuality)
	r.With(guard).Get("/internal/v1/platform-admin/analytics/studio", h.platformAdminStudio)
	r.With(guard).Get("/internal/v1/platform-admin/analytics/realtime", h.platformAdminRealtime)
}

type platformWebMetric struct {
	Availability string   `json:"availability"`
	Value        *float64 `json:"value"`
	Reason       string   `json:"reason,omitempty"`
	Source       string   `json:"source,omitempty"`
	Population   string   `json:"population,omitempty"`
}

func platformWebCount(value uint64, population string) platformWebMetric {
	n := float64(value)
	return platformWebMetric{Availability: "available", Value: &n, Source: "first_party_consent", Population: population}
}

type platformWebUnavailable struct {
	Availability string `json:"availability"`
	Reason       string `json:"reason"`
}

type platformWebSummary struct {
	Surface               string                 `json:"surface"`
	Population            string                 `json:"population"`
	From                  time.Time              `json:"from"`
	To                    time.Time              `json:"to"`
	Now                   time.Time              `json:"now"`
	Users                 platformWebMetric      `json:"users"`
	Sessions              platformWebMetric      `json:"sessions"`
	SessionsPerUser       platformWebMetric      `json:"sessions_per_user"`
	AverageEngagedSeconds platformWebMetric      `json:"average_engaged_seconds"`
	ActiveNow             platformWebMetric      `json:"active_now"`
	Active30m             platformWebMetric      `json:"active_30m"`
	DAU                   platformWebMetric      `json:"dau"`
	WAU                   platformWebMetric      `json:"wau"`
	MAU                   platformWebMetric      `json:"mau"`
	TopRoutes             platformWebUnavailable `json:"top_routes"`
	TopFeatures           platformWebUnavailable `json:"top_features"`
	RetentionD7           platformWebUnavailable `json:"retention_d7"`
}

type platformWebPoint struct {
	Timestamp time.Time `json:"timestamp"`
	Users     uint64    `json:"users"`
	Sessions  uint64    `json:"sessions"`
	Events    uint64    `json:"events"`
}

type platformWebSeries struct {
	Availability string             `json:"availability"`
	Bucket       string             `json:"bucket"`
	Points       []platformWebPoint `json:"points"`
}

type platformWebReport struct {
	TimeZone string             `json:"time_zone"`
	Bucket   string             `json:"bucket"`
	Summary  platformWebSummary `json:"summary"`
	Series   platformWebSeries  `json:"series"`
}

func (h *Handler) platformWebsitePeriod(r *http.Request) (domain.TimeRange, error) {
	query := r.URL.Query()
	for _, key := range []string{"from", "to", "bucket"} {
		if len(query[key]) != 1 || strings.TrimSpace(query[key][0]) == "" {
			return domain.TimeRange{}, domain.ErrInvalidQuery
		}
	}
	period, err := parsePeriod(r, h.now(), min(h.maxRangeDays, 366))
	if err != nil || period.From.IsZero() || period.To.IsZero() {
		return domain.TimeRange{}, domain.ErrInvalidQuery
	}
	period.Bucket = query.Get("bucket")
	switch period.Bucket {
	case "day", "week", "month", "year":
	default:
		return domain.TimeRange{}, domain.ErrInvalidQuery
	}
	return period, nil
}

func (h *Handler) platformAdminWeb(w http.ResponseWriter, r *http.Request) {
	period, err := h.platformWebsitePeriod(r)
	if err != nil {
		h.writeResult(w, nil, err)
		return
	}
	if h.webTraffic == nil {
		writeError(w, http.StatusServiceUnavailable, "WEBSITE_PRODUCER_UNAVAILABLE", "Website analytics is not configured")
		return
	}
	report, err := h.webTraffic.PlatformWebsiteReport(r.Context(), period)
	if err != nil {
		h.writeResult(w, nil, err)
		return
	}
	unknown := platformWebMetric{Availability: "unknown", Reason: "heartbeat_producer_missing"}
	calendarUnknown := platformWebMetric{Availability: "unknown", Reason: "calendar_population_not_measured"}
	ratio := platformWebMetric{Availability: "unknown", Reason: "zero_visitor_denominator"}
	if report.Summary.AverageSessionsPerVisitor != nil {
		ratio = platformWebMetric{Availability: "available", Value: report.Summary.AverageSessionsPerVisitor, Source: report.Source, Population: "sessions/consented_visitor_id"}
	}
	summary := platformWebSummary{
		Surface: "website", Population: "consented_visitor_ids", From: report.From, To: report.To, Now: h.now().UTC(),
		Users: platformWebCount(report.Summary.UniqueVisitors, "consented_visitor_ids"), Sessions: platformWebCount(report.Summary.Sessions, "website_sessions"),
		SessionsPerUser: ratio, AverageEngagedSeconds: unknown, ActiveNow: unknown, Active30m: unknown,
		DAU: calendarUnknown, WAU: calendarUnknown, MAU: calendarUnknown,
		TopRoutes:   platformWebUnavailable{"unavailable", "route_event_ranking_not_measured"},
		TopFeatures: platformWebUnavailable{"unavailable", "feature_event_ranking_not_measured"},
		RetentionD7: platformWebUnavailable{"unavailable", "retention_cohort_not_measured"},
	}
	points := make([]platformWebPoint, 0, len(report.Points))
	for _, p := range report.Points {
		points = append(points, platformWebPoint{p.Timestamp, p.UniqueVisitors, p.Sessions, p.PageViews + p.Clicks})
	}
	h.writeResult(w, platformWebReport{report.TimeZone, report.Bucket, summary, platformWebSeries{"available", report.Bucket, points}}, nil)
}
