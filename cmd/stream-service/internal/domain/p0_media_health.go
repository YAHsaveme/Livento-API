package domain

import "time"

// P0-FB-020: the read-only media health view the API failure supervisor consumes through an
// internal route. It never carries a stream URL, a key or provider text.

// Open-interval reasons the media join writes (P0-FB-010 observations plus P0-FB-020 F7).
const (
	MediaReasonLiveEndedExternally = "live_ended_externally"
	MediaReasonIngestUnhealthy     = "ingest_unhealthy"
	MediaReasonEgressNotActive     = "egress_not_active"
)

// MediaHealthView describes one (tenant, session, generation) media row.
type MediaHealthView struct {
	Generation string `json:"generation"`
	State      string `json:"state"`
	// Unusable lists the intervals that are still open (EndedAt is nil).
	Unusable []MediaInterval `json:"unusable"`
	// PlatformUnknownSince is the last time the platform was positively observed OK while the Live is
	// published and the observation has since gone stale (unreadable, ended or deleted outside
	// Livento, or the monitor is not running). Nil when fresh or when no Live is published.
	PlatformUnknownSince *time.Time   `json:"platform_unknown_since"`
	MediaLastOKAt        *time.Time   `json:"media_last_ok_at"`
	PlatformLastOKAt     *time.Time   `json:"platform_last_ok_at"`
	Cleanup              MediaCleanup `json:"cleanup"`
}
