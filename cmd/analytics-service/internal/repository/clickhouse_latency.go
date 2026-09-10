package repository

import (
	"context"
	"fmt"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (r *ClickHouseRepository) LatencyMetrics(ctx context.Context, tenantID string, query domain.LatencyQuery) (domain.LatencySummary, []domain.LatencyPoint, error) {
	bucket, err := metricBucketExpression(query.Interval)
	if err != nil {
		return domain.LatencySummary{}, nil, err
	}
	where, args := metricWhere(tenantID, query.Period, query.SessionID)
	where += " AND latency_ms>0"
	where, args = appendMetricFilter(where, args, "model_id", query.ModelID)

	var summary domain.LatencySummary
	summarySQL := `SELECT count(), ifNotFinite(avg(toFloat64(latency_ms)), 0),
ifNotFinite(quantileTDigest(0.50)(latency_ms), 0), ifNotFinite(quantileTDigest(0.90)(latency_ms), 0),
ifNotFinite(quantileTDigest(0.95)(latency_ms), 0), ifNotFinite(quantileTDigest(0.99)(latency_ms), 0), max(latency_ms)
FROM ai_events FINAL WHERE ` + where
	if err := r.db.QueryRowContext(ctx, summarySQL, args...).Scan(
		&summary.SampleCount, &summary.AverageMS, &summary.P50MS, &summary.P90MS,
		&summary.P95MS, &summary.P99MS, &summary.MaxMS,
	); err != nil {
		return domain.LatencySummary{}, nil, fmt.Errorf("query latency summary: %w", err)
	}

	pointsSQL := fmt.Sprintf(`SELECT %s AS bucket, count(), avg(toFloat64(latency_ms)),
quantileTDigest(0.50)(latency_ms), quantileTDigest(0.95)(latency_ms), quantileTDigest(0.99)(latency_ms)
FROM ai_events FINAL WHERE %s
GROUP BY bucket ORDER BY bucket`, bucket, where)
	rows, err := r.db.QueryContext(ctx, pointsSQL, args...)
	if err != nil {
		return domain.LatencySummary{}, nil, fmt.Errorf("query latency series: %w", err)
	}
	defer rows.Close()
	points := make([]domain.LatencyPoint, 0)
	for rows.Next() {
		var point domain.LatencyPoint
		if err := rows.Scan(&point.Timestamp, &point.SampleCount, &point.AverageMS, &point.P50MS, &point.P95MS, &point.P99MS); err != nil {
			return domain.LatencySummary{}, nil, fmt.Errorf("scan latency series: %w", err)
		}
		points = append(points, point)
	}
	return summary, points, rows.Err()
}
