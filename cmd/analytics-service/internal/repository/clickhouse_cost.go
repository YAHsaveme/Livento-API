package repository

import (
	"context"
	"fmt"
	"strings"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (r *ClickHouseRepository) CostMetrics(ctx context.Context, tenantID string, query domain.CostQuery) (domain.CostAggregate, []domain.CostBucket, []domain.CostGroup, error) {
	bucket, err := metricBucketExpression(query.Interval)
	if err != nil {
		return domain.CostAggregate{}, nil, nil, err
	}
	costBucket := strings.ReplaceAll(bucket, "occurred_at", "event_occurred_at")
	where, args := metricWhere(tenantID, query.Period, query.SessionID)
	where += " AND cost_micros>0 AND source_event_id!=''"
	base := `SELECT source_event_id,
argMax(cost_micros, ingestion_version) AS event_cost_micros,
argMax(provider, ingestion_version) AS event_provider,
argMax(model_id, ingestion_version) AS event_model_id,
argMax(occurred_at, ingestion_version) AS event_occurred_at
FROM usage_events FINAL WHERE ` + where + ` GROUP BY source_event_id`

	var aggregate domain.CostAggregate
	if err := r.db.QueryRowContext(ctx, "SELECT sum(event_cost_micros), count() FROM ("+base+")", args...).Scan(&aggregate.TotalMicros, &aggregate.EventCount); err != nil {
		return domain.CostAggregate{}, nil, nil, fmt.Errorf("query cost summary: %w", err)
	}

	pointsSQL := fmt.Sprintf(`SELECT %s AS bucket, sum(event_cost_micros), count()
FROM (%s) GROUP BY bucket ORDER BY bucket`, costBucket, base)
	rows, err := r.db.QueryContext(ctx, pointsSQL, args...)
	if err != nil {
		return domain.CostAggregate{}, nil, nil, fmt.Errorf("query cost series: %w", err)
	}
	buckets := make([]domain.CostBucket, 0)
	for rows.Next() {
		var item domain.CostBucket
		if err := rows.Scan(&item.Timestamp, &item.CostMicros, &item.EventCount); err != nil {
			rows.Close()
			return domain.CostAggregate{}, nil, nil, fmt.Errorf("scan cost series: %w", err)
		}
		buckets = append(buckets, item)
	}
	if err := rows.Close(); err != nil {
		return domain.CostAggregate{}, nil, nil, err
	}
	if err := rows.Err(); err != nil {
		return domain.CostAggregate{}, nil, nil, err
	}

	groupColumn := "event_provider"
	if query.GroupBy == "model" {
		groupColumn = "event_model_id"
	}
	groupSQL := fmt.Sprintf(`SELECT if(empty(%s), 'unknown', %s) AS group_key,
sum(event_cost_micros), count() FROM (%s)
GROUP BY group_key ORDER BY sum(event_cost_micros) DESC LIMIT 20`, groupColumn, groupColumn, base)
	groupRows, err := r.db.QueryContext(ctx, groupSQL, args...)
	if err != nil {
		return domain.CostAggregate{}, nil, nil, fmt.Errorf("query cost breakdown: %w", err)
	}
	defer groupRows.Close()
	groups := make([]domain.CostGroup, 0)
	for groupRows.Next() {
		var item domain.CostGroup
		if err := groupRows.Scan(&item.Key, &item.CostMicros, &item.EventCount); err != nil {
			return domain.CostAggregate{}, nil, nil, fmt.Errorf("scan cost breakdown: %w", err)
		}
		groups = append(groups, item)
	}
	return aggregate, buckets, groups, groupRows.Err()
}
