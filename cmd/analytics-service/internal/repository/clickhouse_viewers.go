package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (r *ClickHouseRepository) ViewerMetrics(ctx context.Context, tenantID string, query domain.ViewerQuery) (domain.ViewerSummary, []domain.ViewerPoint, error) {
	bucket, err := metricBucketExpression(query.Interval)
	if err != nil {
		return domain.ViewerSummary{}, nil, err
	}
	where, args := metricWhere(tenantID, query.Period, query.SessionID)
	where, args = appendMetricFilter(where, args, "platform", query.Platform)

	var summary domain.ViewerSummary
	var latestAt time.Time
	summarySQL := `SELECT
argMax(viewer_count, tuple(occurred_at, ingestion_version)),
max(viewer_count), ifNotFinite(avg(toFloat64(viewer_count)), 0), count(), max(occurred_at)
FROM viewer_count_events FINAL WHERE ` + where
	if err := r.db.QueryRowContext(ctx, summarySQL, args...).Scan(
		&summary.LatestViewers, &summary.PeakViewers, &summary.AverageViewers, &summary.SampleCount, &latestAt,
	); err != nil {
		return domain.ViewerSummary{}, nil, fmt.Errorf("query viewer summary: %w", err)
	}
	if summary.SampleCount > 0 && latestAt.Year() > 1970 {
		latestAt = latestAt.UTC()
		summary.LatestAt = &latestAt
	}

	pointsSQL := fmt.Sprintf(`SELECT %s AS bucket,
argMax(viewer_count, tuple(occurred_at, ingestion_version)),
max(viewer_count), avg(toFloat64(viewer_count)), count()
FROM viewer_count_events FINAL WHERE %s
GROUP BY bucket ORDER BY bucket`, bucket, where)
	rows, err := r.db.QueryContext(ctx, pointsSQL, args...)
	if err != nil {
		return domain.ViewerSummary{}, nil, fmt.Errorf("query viewer series: %w", err)
	}
	defer rows.Close()
	points := make([]domain.ViewerPoint, 0)
	for rows.Next() {
		var point domain.ViewerPoint
		if err := rows.Scan(&point.Timestamp, &point.LatestViewers, &point.PeakViewers, &point.AverageViewers, &point.SampleCount); err != nil {
			return domain.ViewerSummary{}, nil, fmt.Errorf("scan viewer series: %w", err)
		}
		points = append(points, point)
	}
	return summary, points, rows.Err()
}
