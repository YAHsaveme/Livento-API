package domain

import "time"

type ViewerQuery struct {
	Period    TimeRange
	SessionID string
	Platform  string
	Interval  string
}

type ViewerSummary struct {
	LatestViewers  uint64     `json:"latest_viewers"`
	PeakViewers    uint64     `json:"peak_viewers"`
	AverageViewers float64    `json:"average_viewers"`
	SampleCount    uint64     `json:"sample_count"`
	LatestAt       *time.Time `json:"latest_at,omitempty"`
}

type ViewerPoint struct {
	Timestamp      time.Time `json:"timestamp"`
	LatestViewers  uint64    `json:"latest_viewers"`
	PeakViewers    uint64    `json:"peak_viewers"`
	AverageViewers float64   `json:"average_viewers"`
	SampleCount    uint64    `json:"sample_count"`
}

type ViewerReport struct {
	From      time.Time     `json:"from"`
	To        time.Time     `json:"to"`
	Interval  string        `json:"interval"`
	SessionID string        `json:"session_id,omitempty"`
	Platform  string        `json:"platform,omitempty"`
	Source    string        `json:"source"`
	Summary   ViewerSummary `json:"summary"`
	Points    []ViewerPoint `json:"points"`
}
