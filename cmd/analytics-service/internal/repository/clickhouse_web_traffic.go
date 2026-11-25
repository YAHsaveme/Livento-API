package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (r *ClickHouseRepository) WriteWebTrafficEvents(ctx context.Context, events []domain.WebTrafficEvent) error {
	if r.db == nil {
		return fmt.Errorf("ClickHouse connection is nil")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin web traffic batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	statement, err := tx.PrepareContext(ctx, `INSERT INTO web_traffic_events (
tenant_id,site_id,event_id,event_type,visitor_id_hash,session_id,path,target_key,referrer_host,device_class,
occurred_at,received_at,ingestion_version,utm_source,utm_medium,utm_campaign
) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return fmt.Errorf("prepare web traffic batch: %w", err)
	}
	defer statement.Close()
	for _, event := range events {
		if _, err := statement.ExecContext(ctx, event.TenantID, event.SiteID, event.EventID, event.EventType,
			event.VisitorIDHash, event.SessionID, event.Path, event.TargetKey, event.ReferrerHost,
			event.DeviceClass, event.OccurredAt, event.ReceivedAt, event.IngestionVersion,
			event.UTMSource, event.UTMMedium, event.UTMCampaign); err != nil {
			return fmt.Errorf("write web traffic event: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit web traffic batch: %w", err)
	}
	return nil
}

func (r *ClickHouseRepository) WebTrafficReport(ctx context.Context, tenantID, siteID string, period domain.TimeRange) (domain.WebTrafficReport, error) {
	bucket, expression, err := webTrafficBucketExpression(period.Bucket)
	if err != nil || tenantID == "" || siteID == "" || period.From.IsZero() || !period.From.Before(period.To) {
		return domain.WebTrafficReport{}, domain.ErrInvalidQuery
	}
	result := domain.WebTrafficReport{From: period.From, To: period.To, SiteID: siteID, TimeZone: "Asia/Ho_Chi_Minh", Bucket: bucket}
	row := r.db.QueryRowContext(ctx, `SELECT
countIf(event_type='page_view'), uniqExact(session_id), uniqExact(visitor_id_hash), countIf(event_type='click'),
uniqExactIf(session_id,event_type='click') FROM web_traffic_events FINAL WHERE `+webTrafficFilter,
		webTrafficFilterArgs(tenantID, siteID, period)...)
	if err := row.Scan(&result.Summary.PageViews, &result.Summary.Sessions, &result.Summary.UniqueVisitors,
		&result.Summary.Clicks, &result.Summary.EngagedSessions); err != nil {
		return domain.WebTrafficReport{}, fmt.Errorf("query web traffic summary: %w", err)
	}
	returningRow := r.db.QueryRowContext(ctx, `SELECT count() FROM (
SELECT visitor_id_hash FROM web_traffic_events FINAL WHERE `+webTrafficFilter+`
GROUP BY visitor_id_hash HAVING uniqExact(session_id)>1)`, webTrafficFilterArgs(tenantID, siteID, period)...)
	if err := returningRow.Scan(&result.Summary.ReturningVisitors); err != nil {
		return domain.WebTrafficReport{}, fmt.Errorf("query returning web visitors: %w", err)
	}
	if result.Summary.Sessions > 0 {
		result.Summary.AverageViewsPerSession = float64(result.Summary.PageViews) / float64(result.Summary.Sessions)
		result.Summary.AverageClicksPerSession = float64(result.Summary.Clicks) / float64(result.Summary.Sessions)
		result.Summary.EngagementRate = float64(result.Summary.EngagedSessions) * 100 / float64(result.Summary.Sessions)
	}
	if result.Summary.UniqueVisitors > 0 {
		ratio := float64(result.Summary.Sessions) / float64(result.Summary.UniqueVisitors)
		result.Summary.AverageSessionsPerVisitor = &ratio
	}

	points, err := r.queryWebTrafficPoints(ctx, tenantID, siteID, period, expression)
	if err != nil {
		return domain.WebTrafficReport{}, err
	}
	result.Points = points
	pages, err := r.queryWebTrafficBreakdown(ctx, tenantID, siteID, period, "page")
	if err != nil {
		return domain.WebTrafficReport{}, err
	}
	result.TopPages = pages
	targets, err := r.queryWebTrafficBreakdown(ctx, tenantID, siteID, period, "target")
	if err != nil {
		return domain.WebTrafficReport{}, err
	}
	result.TopTargets = targets
	frequency, err := r.queryWebTrafficFrequency(ctx, tenantID, siteID, period)
	if err != nil {
		return domain.WebTrafficReport{}, err
	}
	result.Frequency = frequency
	return result, nil
}

// Only fixed expressions enter SQL. Monday weeks and all other boundaries are
// computed in HCM before converting the bucket label back to a UTC instant.
func webTrafficBucketExpression(bucket string) (string, string, error) {
	if bucket == "" {
		bucket = "day"
	}
	var interval string
	switch bucket {
	case "day":
		interval = "DAY"
	case "week":
		interval = "WEEK"
	case "month":
		interval = "MONTH"
	case "year":
		interval = "YEAR"
	default:
		return "", "", domain.ErrInvalidQuery
	}
	return bucket, "toTimeZone(toDateTime(toStartOfInterval(occurred_at, INTERVAL 1 " + interval + ", 'Asia/Ho_Chi_Minh'), 'Asia/Ho_Chi_Minh'), 'UTC')", nil
}

func (r *ClickHouseRepository) queryWebTrafficPoints(ctx context.Context, tenantID, siteID string, period domain.TimeRange, expression string) ([]domain.WebTrafficPoint, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+expression+` AS bucket,
countIf(event_type='page_view'),uniqExact(session_id),uniqExact(visitor_id_hash),countIf(event_type='click')
FROM web_traffic_events FINAL WHERE `+webTrafficFilter+`
GROUP BY bucket ORDER BY bucket`, webTrafficFilterArgs(tenantID, siteID, period)...)
	if err != nil {
		return nil, fmt.Errorf("query web traffic points: %w", err)
	}
	defer rows.Close()
	points := make([]domain.WebTrafficPoint, 0)
	for rows.Next() {
		var point domain.WebTrafficPoint
		if err := rows.Scan(&point.Timestamp, &point.PageViews, &point.Sessions, &point.UniqueVisitors, &point.Clicks); err != nil {
			return nil, err
		}
		points = append(points, point)
	}
	return points, rows.Err()
}

func (r *ClickHouseRepository) queryWebTrafficBreakdown(ctx context.Context, tenantID, siteID string, period domain.TimeRange, kind string) ([]domain.WebTrafficBreakdownItem, error) {
	var query string
	if kind == "page" {
		query = `SELECT path,count(),toUInt64(0),uniqExact(session_id),uniqExact(visitor_id_hash)
FROM web_traffic_events FINAL WHERE ` + webTrafficFilter + ` AND event_type='page_view'
GROUP BY path ORDER BY count() DESC LIMIT 8`
	} else {
		query = `SELECT target_key,toUInt64(0),count(),uniqExact(session_id),uniqExact(visitor_id_hash)
FROM web_traffic_events FINAL WHERE ` + webTrafficFilter + ` AND event_type='click' AND target_key!=''
GROUP BY target_key ORDER BY count() DESC LIMIT 8`
	}
	rows, err := r.db.QueryContext(ctx, query, webTrafficFilterArgs(tenantID, siteID, period)...)
	if err != nil {
		return nil, fmt.Errorf("query web traffic %s breakdown: %w", kind, err)
	}
	defer rows.Close()
	items := make([]domain.WebTrafficBreakdownItem, 0)
	for rows.Next() {
		var item domain.WebTrafficBreakdownItem
		if err := rows.Scan(&item.Key, &item.PageViews, &item.Clicks, &item.Sessions, &item.UniqueVisitors); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r *ClickHouseRepository) queryWebTrafficFrequency(ctx context.Context, tenantID, siteID string, period domain.TimeRange) ([]domain.WebTrafficFrequencyBucket, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT multiIf(session_count=1,'1 phiên',session_count<=3,'2-3 phiên','4+ phiên') AS bucket,count()
FROM (SELECT visitor_id_hash,uniqExact(session_id) AS session_count FROM web_traffic_events FINAL
WHERE `+webTrafficFilter+` GROUP BY visitor_id_hash)
GROUP BY bucket ORDER BY multiIf(bucket='1 phiên',1,bucket='2-3 phiên',2,3)`, webTrafficFilterArgs(tenantID, siteID, period)...)
	if err != nil {
		return nil, fmt.Errorf("query web traffic frequency: %w", err)
	}
	defer rows.Close()
	items := make([]domain.WebTrafficFrequencyBucket, 0)
	for rows.Next() {
		var item domain.WebTrafficFrequencyBucket
		if err := rows.Scan(&item.Bucket, &item.Visitors); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

var _ domain.WebTrafficRepository = (*ClickHouseRepository)(nil)
var _ = sql.ErrNoRows

const webTrafficFilter = `tenant_id=? AND site_id=? AND occurred_at>=fromUnixTimestamp64Milli(?, 'UTC') AND occurred_at<fromUnixTimestamp64Milli(?, 'UTC')`

func webTrafficFilterArgs(tenantID, siteID string, period domain.TimeRange) []any {
	return []any{tenantID, siteID, ceilUnixMilli(period.From), ceilUnixMilli(period.To)}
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
