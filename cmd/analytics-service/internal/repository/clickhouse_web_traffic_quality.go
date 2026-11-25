package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (r *ClickHouseRepository) WebTrafficQuality(ctx context.Context, tenantID, siteID string, period domain.TimeRange) (domain.WebTrafficQuality, error) {
	if r.db == nil {
		return domain.WebTrafficQuality{}, fmt.Errorf("ClickHouse connection is nil")
	}
	var received, occurred sql.NullTime
	err := r.db.QueryRowContext(ctx, `SELECT maxOrNull(received_at), maxOrNull(occurred_at)
FROM web_traffic_events FINAL WHERE `+webTrafficFilter,
		webTrafficFilterArgs(tenantID, siteID, period)...).Scan(&received, &occurred)
	if err != nil {
		return domain.WebTrafficQuality{}, fmt.Errorf("query website quality: %w", err)
	}
	var quality domain.WebTrafficQuality
	if received.Valid {
		value := received.Time.UTC()
		quality.LatestReceived = &value
	}
	if occurred.Valid {
		value := occurred.Time.UTC()
		quality.LatestOccurred = &value
	}
	return quality, nil
}
