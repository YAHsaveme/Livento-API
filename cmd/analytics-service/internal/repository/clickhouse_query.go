package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (r *ClickHouseRepository) Overview(ctx context.Context, tenantID string, period domain.TimeRange) (domain.Overview, error) {
	result := domain.Overview{From: period.From, To: period.To}
	queries := []struct {
		query string
		scan  func(*sql.Row) error
	}{
		{`SELECT countIf(event_type='stream.session.started'), countIf(event_type='stream.session.ended'), countIf(event_type IN ('stream.session.failed','stream.session.emergency_stopped')) FROM stream_events FINAL WHERE tenant_id=? AND occurred_at>=? AND occurred_at<?`, func(row *sql.Row) error {
			return row.Scan(&result.StreamsStarted, &result.StreamsCompleted, &result.StreamsFailed)
		}},
		{`SELECT count(), uniqExactIf(viewer_id_hash, viewer_id_hash!='') FROM engagement_events FINAL WHERE tenant_id=? AND occurred_at>=? AND occurred_at<?`, func(row *sql.Row) error { return row.Scan(&result.Engagements, &result.UniqueViewers) }},
		{`SELECT countIf(status IN ('completed','failed')), countIf(status='failed'), sum(input_tokens), sum(output_tokens), sum(gpu_seconds) FROM ai_events FINAL WHERE tenant_id=? AND occurred_at>=? AND occurred_at<?`, func(row *sql.Row) error {
			return row.Scan(&result.AIRequests, &result.AIFailures, &result.InputTokens, &result.OutputTokens, &result.GPUSeconds)
		}},
		{`SELECT count() FROM moderation_events FINAL WHERE tenant_id=? AND occurred_at>=? AND occurred_at<?`, func(row *sql.Row) error { return row.Scan(&result.ModerationFlags) }},
	}
	for _, item := range queries {
		if err := item.scan(r.db.QueryRowContext(ctx, item.query, tenantID, period.From, period.To)); err != nil {
			return domain.Overview{}, fmt.Errorf("query analytics overview: %w", err)
		}
	}
	return result, nil
}

func (r *ClickHouseRepository) TimeSeries(ctx context.Context, tenantID, metric, interval string, period domain.TimeRange) ([]domain.TimeSeriesPoint, error) {
	bucket, ok := map[string]string{"hour": "toStartOfHour(occurred_at)", "day": "toStartOfDay(occurred_at)", "week": "toStartOfWeek(occurred_at)"}[interval]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported interval %q", domain.ErrInvalidQuery, interval)
	}
	metricSQL, ok := map[string]string{
		"streams_started":  "stream_events FINAL|countIf(event_type='stream.session.started')",
		"engagements":      "engagement_events FINAL|count()",
		"ai_requests":      "ai_events FINAL|countIf(status IN ('completed','failed'))",
		"ai_failures":      "ai_events FINAL|countIf(status='failed')",
		"gpu_seconds":      "ai_events FINAL|sum(gpu_seconds)",
		"tokens":           "ai_events FINAL|sum(input_tokens + output_tokens)",
		"moderation_flags": "moderation_events FINAL|count()",
		"usage":            "usage_events FINAL|sum(billable_quantity)",
	}[metric]
	if !ok {
		return nil, fmt.Errorf("%w: unsupported metric %q", domain.ErrInvalidQuery, metric)
	}
	parts := splitMetric(metricSQL)
	query := fmt.Sprintf("SELECT %s AS bucket, toFloat64(%s) AS value FROM %s WHERE tenant_id=? AND occurred_at>=? AND occurred_at<? GROUP BY bucket ORDER BY bucket", bucket, parts[1], parts[0])
	rows, err := r.db.QueryContext(ctx, query, tenantID, period.From, period.To)
	if err != nil {
		return nil, fmt.Errorf("query analytics time series: %w", err)
	}
	defer rows.Close()
	out := make([]domain.TimeSeriesPoint, 0)
	for rows.Next() {
		var point domain.TimeSeriesPoint
		if err := rows.Scan(&point.Timestamp, &point.Value); err != nil {
			return nil, err
		}
		out = append(out, point)
	}
	return out, rows.Err()
}

func (r *ClickHouseRepository) UsageBreakdown(ctx context.Context, tenantID string, period domain.TimeRange) ([]domain.BreakdownItem, error) {
	return r.breakdown(ctx, `SELECT usage_type, sum(billable_quantity), count() FROM usage_events FINAL WHERE tenant_id=? AND occurred_at>=? AND occurred_at<? GROUP BY usage_type ORDER BY sum(billable_quantity) DESC`, tenantID, period)
}

func (r *ClickHouseRepository) PlatformBreakdown(ctx context.Context, tenantID string, period domain.TimeRange) ([]domain.BreakdownItem, error) {
	return r.breakdown(ctx, `SELECT platform, toFloat64(count()), count() FROM engagement_events FINAL WHERE tenant_id=? AND occurred_at>=? AND occurred_at<? GROUP BY platform ORDER BY count() DESC`, tenantID, period)
}

func (r *ClickHouseRepository) breakdown(ctx context.Context, query, tenantID string, period domain.TimeRange) ([]domain.BreakdownItem, error) {
	rows, err := r.db.QueryContext(ctx, query, tenantID, period.From, period.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.BreakdownItem, 0)
	for rows.Next() {
		var item domain.BreakdownItem
		if err := rows.Scan(&item.Key, &item.Quantity, &item.Events); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *ClickHouseRepository) StreamSummary(ctx context.Context, tenantID, sessionID string) (domain.StreamSummary, error) {
	var result domain.StreamSummary
	var startedAt, endedAt time.Time
	err := r.db.QueryRowContext(ctx, `SELECT session_id, argMax(platform,tuple(occurred_at,ingestion_version)), argMax(status,tuple(occurred_at,ingestion_version)), minIf(occurred_at,event_type='stream.session.started'), maxIf(occurred_at,event_type IN ('stream.session.ended','stream.session.canceled','stream.session.failed','stream.session.emergency_stopped')) FROM stream_events FINAL WHERE tenant_id=? AND session_id=? GROUP BY session_id`, tenantID, sessionID).Scan(&result.SessionID, &result.Platform, &result.Status, &startedAt, &endedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.StreamSummary{}, sql.ErrNoRows
	}
	if err != nil {
		return domain.StreamSummary{}, err
	}
	if startedAt.Year() > 1970 {
		result.StartedAt = &startedAt
	}
	if endedAt.Year() > 1970 {
		result.EndedAt = &endedAt
	}
	if result.StartedAt != nil && result.EndedAt != nil && endedAt.After(startedAt) {
		result.DurationSeconds = uint64(endedAt.Sub(startedAt).Seconds())
	}
	if err := r.db.QueryRowContext(ctx, `SELECT count() FROM engagement_events FINAL WHERE tenant_id=? AND session_id=?`, tenantID, sessionID).Scan(&result.Engagements); err != nil {
		return domain.StreamSummary{}, err
	}
	if err := r.db.QueryRowContext(ctx, `SELECT countIf(status IN ('completed','failed')), countIf(status='failed'), sum(gpu_seconds) FROM ai_events FINAL WHERE tenant_id=? AND session_id=?`, tenantID, sessionID).Scan(&result.AIRequests, &result.AIFailures, &result.GPUSeconds); err != nil {
		return domain.StreamSummary{}, err
	}
	return result, nil
}

func splitMetric(value string) [2]string {
	for i := 0; i < len(value); i++ {
		if value[i] == '|' {
			return [2]string{value[:i], value[i+1:]}
		}
	}
	return [2]string{"", ""}
}
