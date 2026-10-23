package repository

import (
	"context"
	"time"
	_ "time/tzdata"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (r *ClickHouseRepository) WriteProductUsage(ctx context.Context, events []domain.ProductUsageEvent) error {
	// WithGranted holds the PostgreSQL consent row FOR UPDATE. Requests for
	// one user serialize across replicas before this check. Logical dedup below
	// also covers ambiguous ClickHouse timeouts.
	pending := make([]domain.ProductUsageEvent, 0, len(events))
	for _, event := range events {
		var count uint64
		if err := r.db.QueryRowContext(ctx, `SELECT count() FROM product_usage_events WHERE tenant_id=? AND user_id_hash=? AND event_id=? AND expires_at>now()`, event.TenantID, event.UserHash, event.EventID).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			pending = append(pending, event)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO product_usage_events (tenant_id,event_id,event_type,user_id_hash,session_id_hash,route_key,feature_key,device_class,occurred_at,received_at,expires_at) VALUES (?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range pending {
		if _, err = stmt.ExecContext(ctx, e.TenantID, e.EventID, e.EventType, e.UserHash, e.SessionHash, e.RouteKey, e.FeatureKey, e.DeviceClass, e.OccurredAt, e.ReceivedAt, e.ExpiresAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Group by the authenticated identity + event ID, across partitions as well as
// batches. A retry with a changed timestamp cannot increase aggregates. argMin
// chooses the first stored payload. No query reads physical duplicate rows.
const productUsageLogicalEvents = `(SELECT tenant_id,user_id_hash,event_id,
 argMin(event_type,received_at) AS event_type,argMin(session_id_hash,received_at) AS session_id_hash,
 argMin(route_key,received_at) AS route_key,argMin(feature_key,received_at) AS feature_key,
 argMin(occurred_at,received_at) AS occurred_at FROM product_usage_events
 WHERE expires_at>now() GROUP BY tenant_id,user_id_hash,event_id)`

func (r *ClickHouseRepository) ProductUsageReport(ctx context.Context, p domain.TimeRange, now time.Time) (domain.ProductUsageStats, error) {
	var s domain.ProductUsageStats
	_, bucket, err := webTrafficBucketExpression(p.Bucket)
	if err != nil {
		return s, err
	}
	if p.From.IsZero() || !p.From.Before(p.To) {
		return s, domain.ErrInvalidQuery
	}
	const pairs = `tuple(tenant_id,user_id_hash)`
	// Heartbeats alone define active users/workspaces. Sessions describe measured
	// browser sessions, not business livestream sessions.
	err = r.db.QueryRowContext(ctx, `SELECT count(),uniqExactIf(`+pairs+`,event_type='activity_heartbeat'),uniqExact(session_id_hash),
 uniqExactIf(tenant_id,event_type='activity_heartbeat'),countIf(feature_key='project_create'),countIf(feature_key='live_prepare')
 FROM `+productUsageLogicalEvents+` WHERE occurred_at>=? AND occurred_at<?`, p.From, p.To).Scan(&s.Events, &s.Users, &s.Sessions, &s.ActiveWorkspaces, &s.Projects, &s.LivePrepare)
	if err != nil {
		return s, err
	}
	day, week, month, err := productUsageCalendarStarts(p.To)
	if err != nil {
		return s, err
	}
	// Calendar windows ending at the selected report boundary (HCM).
	err = r.db.QueryRowContext(ctx, `SELECT uniqExactIf(`+pairs+`,occurred_at>=?),uniqExactIf(`+pairs+`,occurred_at>=?),uniqExactIf(`+pairs+`,occurred_at>=?)
 FROM `+productUsageLogicalEvents+` WHERE event_type='activity_heartbeat' AND occurred_at>=? AND occurred_at<?`, day, week, month, minTime(week, month), p.To).Scan(&s.DAU, &s.WAU, &s.MAU)
	if err != nil {
		return s, err
	}
	err = r.db.QueryRowContext(ctx, `SELECT uniqExactIf(`+pairs+`,event_type='activity_heartbeat' AND occurred_at>=?),uniqExactIf(`+pairs+`,event_type='activity_heartbeat'),
 uniqExactIf(session_id_hash,event_type='activity_heartbeat' AND occurred_at>=?),uniqExactIf(session_id_hash,event_type='activity_heartbeat'),
 uniqExactIf(session_id_hash,occurred_at>=?),uniqExact(session_id_hash)
 FROM `+productUsageLogicalEvents+` WHERE occurred_at>=? AND occurred_at<?`, now.Add(-120*time.Second), now.Add(-120*time.Second), now.Add(-120*time.Second), now.Add(-30*time.Minute), now).Scan(&s.ActiveNow, &s.Active30m, &s.Sessions2m, &s.Sessions30m, &s.TotalSessions2m, &s.TotalSessions30m)
	if err != nil {
		return s, err
	}
	// Distinct heartbeat instants prevent different event IDs at the same instant
	// from inflating time. Only intervals <=45s between visible heartbeats count;
	// offline gaps, first heartbeat and trailing time contribute no duration.
	err = r.db.QueryRowContext(ctx, `SELECT count(),coalesce(sum(seconds),0)
 FROM (SELECT session_id_hash,arraySum(arrayMap(x -> if(x<=45000,x/1000.,0.),arrayDifference(arraySort(groupUniqArray(toUnixTimestamp64Milli(occurred_at)))))) AS seconds
 FROM `+productUsageLogicalEvents+` WHERE event_type='activity_heartbeat' AND occurred_at>=? AND occurred_at<? GROUP BY session_id_hash)`, p.From, p.To).Scan(&s.CoveredSessions, &s.EngagedSeconds)
	if err != nil {
		return s, err
	}
	for _, item := range []struct {
		column, kind string
		out          *[]domain.ProductUsageBreakdown
	}{{"route_key", "screen_view", &s.Routes}, {"feature_key", "feature_use", &s.Features}} {
		rows, e := r.db.QueryContext(ctx, `SELECT `+item.column+`,count() AS n FROM `+productUsageLogicalEvents+` WHERE event_type=? AND occurred_at>=? AND occurred_at<? GROUP BY `+item.column+` ORDER BY n DESC,`+item.column+` LIMIT 8`, item.kind, p.From, p.To)
		if e != nil {
			return s, e
		}
		*item.out = []domain.ProductUsageBreakdown{}
		for rows.Next() {
			var v domain.ProductUsageBreakdown
			if e = rows.Scan(&v.Key, &v.Events); e != nil {
				rows.Close()
				return s, e
			}
			*item.out = append(*item.out, v)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return s, e
		}
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+bucket+` AS bucket,uniqExactIf(`+pairs+`,event_type='activity_heartbeat'),uniqExact(session_id_hash),count() FROM `+productUsageLogicalEvents+` WHERE occurred_at>=? AND occurred_at<? GROUP BY bucket ORDER BY bucket`, p.From, p.To)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	s.Points = []domain.ProductUsagePoint{}
	for rows.Next() {
		var v domain.ProductUsagePoint
		if err = rows.Scan(&v.Timestamp, &v.Users, &v.Sessions, &v.Events); err != nil {
			return s, err
		}
		s.Points = append(s.Points, v)
	}
	return s, rows.Err()
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func productUsageCalendarStarts(to time.Time) (day, week, month time.Time, err error) {
	loc, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		return day, week, month, err
	}
	// The report is half-open. Midnight belongs to the next bucket, so take
	// the calendar containing the last included instant at an exact boundary.
	end := to.Add(-time.Nanosecond).In(loc)
	y, m, d := end.Date()
	day = time.Date(y, m, d, 0, 0, 0, 0, loc)
	week = day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
	month = time.Date(y, m, 1, 0, 0, 0, 0, loc)
	return day, week, month, nil
}
