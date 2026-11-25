package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (r *ClickHouseRepository) WebTrafficQuality(ctx context.Context, tenantID, siteID string, period domain.TimeRange) (domain.WebTrafficQuality, error) {
	if r.db == nil {
		return domain.WebTrafficQuality{}, fmt.Errorf("ClickHouse connection is nil")
	}
	var received, occurred sql.NullTime
	err := r.db.QueryRowContext(ctx, `SELECT maxOrNull(received_at), maxOrNull(occurred_at)
FROM web_traffic_events FINAL WHERE tenant_id=? AND site_id=? AND occurred_at>=fromUnixTimestamp64Milli(?, 'UTC') AND occurred_at<fromUnixTimestamp64Milli(?, 'UTC')`,
		tenantID, siteID, ceilUnixMilli(period.From), ceilUnixMilli(period.To)).Scan(&received, &occurred)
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

// A stored millisecond is inside [from,to) exactly when it is inside
// [ceil(from),ceil(to)) at the same precision. Plain driver time.Time binds
// truncate to seconds.
func ceilUnixMilli(t time.Time) int64 {
	millis := t.UnixMilli()
	if t.Nanosecond()%int(time.Millisecond) != 0 {
		millis++
	}
	return millis
}
