package domain

import (
	"context"
	"errors"
	"time"
)

var ErrInvalidWebTraffic = errors.New("invalid web traffic event")

type WebTrafficInputEvent struct {
	EventID      string    `json:"event_id"`
	EventType    string    `json:"event_type"`
	SessionID    string    `json:"session_id"`
	Path         string    `json:"path"`
	TargetKey    string    `json:"target_key,omitempty"`
	ReferrerHost string    `json:"referrer_host,omitempty"`
	UTMSource    string    `json:"utm_source,omitempty"`
	UTMMedium    string    `json:"utm_medium,omitempty"`
	UTMCampaign  string    `json:"utm_campaign,omitempty"`
	DeviceClass  string    `json:"device_class"`
	OccurredAt   time.Time `json:"occurred_at"`
}

type WebTrafficBatch struct {
	Events []WebTrafficInputEvent `json:"events"`
}

type WebTrafficEvent struct {
	TenantID         string
	SiteID           string
	EventID          string
	EventType        string
	VisitorIDHash    string
	SessionID        string
	Path             string
	TargetKey        string
	ReferrerHost     string
	UTMSource        string `json:"utm_source,omitempty"`
	UTMMedium        string `json:"utm_medium,omitempty"`
	UTMCampaign      string `json:"utm_campaign,omitempty"`
	DeviceClass      string
	OccurredAt       time.Time
	ReceivedAt       time.Time
	IngestionVersion uint64
}

type WebTrafficSummary struct {
	PageViews                 uint64   `json:"page_views"`
	Sessions                  uint64   `json:"sessions"`
	UniqueVisitors            uint64   `json:"unique_visitors"`
	Clicks                    uint64   `json:"clicks"`
	EngagedSessions           uint64   `json:"engaged_sessions"`
	ReturningVisitors         uint64   `json:"returning_visitors"`
	AverageViewsPerSession    float64  `json:"average_views_per_session"`
	AverageClicksPerSession   float64  `json:"average_clicks_per_session"`
	AverageSessionsPerVisitor *float64 `json:"average_sessions_per_visitor"`
	EngagementRate            float64  `json:"engagement_rate"`
}

type WebTrafficPoint struct {
	Timestamp      time.Time `json:"timestamp"`
	PageViews      uint64    `json:"page_views"`
	Sessions       uint64    `json:"sessions"`
	UniqueVisitors uint64    `json:"unique_visitors"`
	Clicks         uint64    `json:"clicks"`
}

type WebTrafficBreakdownItem struct {
	Key            string `json:"key"`
	PageViews      uint64 `json:"page_views"`
	Clicks         uint64 `json:"clicks"`
	Sessions       uint64 `json:"sessions"`
	UniqueVisitors uint64 `json:"unique_visitors"`
}

type WebTrafficFrequencyBucket struct {
	Bucket   string `json:"bucket"`
	Visitors uint64 `json:"visitors"`
}

type WebTrafficReport struct {
	TimeZone   string                      `json:"time_zone"`
	Bucket     string                      `json:"bucket"`
	From       time.Time                   `json:"from"`
	To         time.Time                   `json:"to"`
	SiteID     string                      `json:"site_id"`
	Source     string                      `json:"source"`
	Summary    WebTrafficSummary           `json:"summary"`
	Points     []WebTrafficPoint           `json:"points"`
	TopPages   []WebTrafficBreakdownItem   `json:"top_pages"`
	TopTargets []WebTrafficBreakdownItem   `json:"top_targets"`
	Frequency  []WebTrafficFrequencyBucket `json:"frequency"`
}

type WebTrafficRepository interface {
	WebTrafficQuality(context.Context, string, string, TimeRange) (WebTrafficQuality, error)
	WriteWebTrafficEvents(context.Context, []WebTrafficEvent) error
	WebTrafficReport(context.Context, string, string, TimeRange) (WebTrafficReport, error)
}
