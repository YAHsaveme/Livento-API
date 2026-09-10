package domain

import "time"

type LatencyQuery struct {
	Period    TimeRange
	SessionID string
	ModelID   string
	Interval  string
}

type LatencySummary struct {
	SampleCount uint64  `json:"sample_count"`
	AverageMS   float64 `json:"average_ms"`
	P50MS       float64 `json:"p50_ms"`
	P90MS       float64 `json:"p90_ms"`
	P95MS       float64 `json:"p95_ms"`
	P99MS       float64 `json:"p99_ms"`
	MaxMS       uint64  `json:"max_ms"`
}

type LatencyPoint struct {
	Timestamp   time.Time `json:"timestamp"`
	SampleCount uint64    `json:"sample_count"`
	AverageMS   float64   `json:"average_ms"`
	P50MS       float64   `json:"p50_ms"`
	P95MS       float64   `json:"p95_ms"`
	P99MS       float64   `json:"p99_ms"`
}

type LatencyReport struct {
	From      time.Time      `json:"from"`
	To        time.Time      `json:"to"`
	Interval  string         `json:"interval"`
	SessionID string         `json:"session_id,omitempty"`
	ModelID   string         `json:"model_id,omitempty"`
	Scope     string         `json:"scope"`
	Unit      string         `json:"unit"`
	Summary   LatencySummary `json:"summary"`
	Points    []LatencyPoint `json:"points"`
}
