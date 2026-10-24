package domain

import "time"

type AnalyticsMetric struct {
	ConsentCoverage        *ProductConsentCoverage `json:"consent_coverage,omitempty"`
	Availability           string                  `json:"availability"`
	Value                  *float64                `json:"value"`
	Reason                 string                  `json:"reason,omitempty"`
	Source                 string                  `json:"source,omitempty"`
	Population             string                  `json:"population,omitempty"`
	WindowSeconds          *int64                  `json:"window_seconds,omitempty"`
	SourceFreshnessSeconds *int64                  `json:"source_freshness_seconds,omitempty"`
	CoveredSessions        *uint64                 `json:"covered_sessions,omitempty"`
	TotalSessions          *uint64                 `json:"total_sessions,omitempty"`
	IntervalCapSeconds     *int64                  `json:"interval_cap_seconds,omitempty"`
}

type AnalyticsBreakdown struct {
	Key    string `json:"key"`
	Events uint64 `json:"events"`
}

type AnalyticsRanking struct {
	ConsentCoverage *ProductConsentCoverage `json:"consent_coverage,omitempty"`
	Availability    string                  `json:"availability"`
	Items           []AnalyticsBreakdown    `json:"items"`
	Reason          string                  `json:"reason,omitempty"`
}

type AnalyticsRetention struct {
	Availability   string   `json:"availability"`
	CohortUsers    *uint64  `json:"cohort_users"`
	ReturningUsers *uint64  `json:"returning_users"`
	Rate           *float64 `json:"rate"`
	Reason         string   `json:"reason,omitempty"`
}

type AnalyticsSummary struct {
	ActiveWorkspaces      *AnalyticsMetric        `json:"active_workspaces,omitempty"`
	Funnel                *AnalyticsProductFunnel `json:"funnel,omitempty"`
	Surface               string                  `json:"surface"`
	Population            string                  `json:"population"`
	From                  time.Time               `json:"from"`
	To                    time.Time               `json:"to"`
	Now                   time.Time               `json:"now"`
	Users                 AnalyticsMetric         `json:"users"`
	Sessions              AnalyticsMetric         `json:"sessions"`
	SessionsPerUser       AnalyticsMetric         `json:"sessions_per_user"`
	AverageEngagedSeconds AnalyticsMetric         `json:"average_engaged_seconds"`
	ActiveNow             AnalyticsMetric         `json:"active_now"`
	Active30m             AnalyticsMetric         `json:"active_30m"`
	DAU                   AnalyticsMetric         `json:"dau"`
	WAU                   AnalyticsMetric         `json:"wau"`
	MAU                   AnalyticsMetric         `json:"mau"`
	TopRoutes             AnalyticsRanking        `json:"top_routes"`
	TopFeatures           AnalyticsRanking        `json:"top_features"`
	RetentionD7           AnalyticsRetention      `json:"retention_d7"`
}

type AnalyticsPoint struct {
	Timestamp time.Time `json:"timestamp"`
	Users     uint64    `json:"users"`
	Sessions  uint64    `json:"sessions"`
	Events    uint64    `json:"events"`
}

type AnalyticsSeries struct {
	Availability string           `json:"availability"`
	Bucket       string           `json:"bucket"`
	Points       []AnalyticsPoint `json:"points"`
	Reason       string           `json:"reason,omitempty"`
}

type AnalyticsSurfaceReport struct {
	TimeZone string           `json:"time_zone"`
	Bucket   string           `json:"bucket"`
	Summary  AnalyticsSummary `json:"summary"`
	Series   AnalyticsSeries  `json:"series"`
}

type AnalyticsRealtimeReport struct {
	StudioPopulation string          `json:"studio_population"`
	Now              time.Time       `json:"now"`
	WebsiteActive5m  AnalyticsMetric `json:"website_active_5m"`
	WebsiteActive30m AnalyticsMetric `json:"website_active_30m"`
	StudioOnline2m   AnalyticsMetric `json:"studio_online_2m"`
}

type AnalyticsProductFunnel struct {
	ProjectCreate AnalyticsMetric `json:"project_create"`
	LivePrepare   AnalyticsMetric `json:"live_prepare"`
	LiveStarted   AnalyticsMetric `json:"live_started"`
	LiveSucceeded AnalyticsMetric `json:"live_succeeded"`
}
