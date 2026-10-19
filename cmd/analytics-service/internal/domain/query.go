package domain

import (
	"context"
	"errors"
	"time"
)

var ErrInvalidQuery = errors.New("invalid analytics query")

type TimeRange struct {
	From time.Time
	To   time.Time
	// Bucket is used only by web traffic reports; empty preserves the day default.
	Bucket string
}

type Overview struct {
	From             time.Time `json:"from"`
	To               time.Time `json:"to"`
	StreamsStarted   uint64    `json:"streams_started"`
	StreamsCompleted uint64    `json:"streams_completed"`
	StreamsFailed    uint64    `json:"streams_failed"`
	Engagements      uint64    `json:"engagements"`
	UniqueViewers    uint64    `json:"unique_viewers"`
	AIRequests       uint64    `json:"ai_requests"`
	AIFailures       uint64    `json:"ai_failures"`
	InputTokens      uint64    `json:"input_tokens"`
	OutputTokens     uint64    `json:"output_tokens"`
	GPUSeconds       float64   `json:"gpu_seconds"`
	ModerationFlags  uint64    `json:"moderation_flags"`
}

type TimeSeriesPoint struct {
	Timestamp time.Time `json:"timestamp"`
	Value     float64   `json:"value"`
}

type BreakdownItem struct {
	Key      string  `json:"key"`
	Quantity float64 `json:"quantity"`
	Events   uint64  `json:"events"`
}

type StreamSummary struct {
	SessionID       string     `json:"session_id"`
	Platform        string     `json:"platform"`
	Status          string     `json:"status"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
	DurationSeconds uint64     `json:"duration_seconds"`
	Engagements     uint64     `json:"engagements"`
	AIRequests      uint64     `json:"ai_requests"`
	AIFailures      uint64     `json:"ai_failures"`
	GPUSeconds      float64    `json:"gpu_seconds"`
}

type QueryRepository interface {
	Overview(ctx context.Context, tenantID string, period TimeRange) (Overview, error)
	TimeSeries(ctx context.Context, tenantID, metric, interval string, period TimeRange) ([]TimeSeriesPoint, error)
	UsageBreakdown(ctx context.Context, tenantID string, period TimeRange) ([]BreakdownItem, error)
	PlatformBreakdown(ctx context.Context, tenantID string, period TimeRange) ([]BreakdownItem, error)
	StreamSummary(ctx context.Context, tenantID, sessionID string) (StreamSummary, error)
}
