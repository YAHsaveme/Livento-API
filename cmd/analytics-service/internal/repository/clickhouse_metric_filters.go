package repository

import (
	"fmt"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func metricBucketExpression(interval string) (string, error) {
	expression, ok := map[string]string{
		"minute": "toStartOfMinute(occurred_at)",
		"5m":     "toStartOfInterval(occurred_at, INTERVAL 5 MINUTE)",
		"15m":    "toStartOfInterval(occurred_at, INTERVAL 15 MINUTE)",
		"hour":   "toStartOfHour(occurred_at)",
		"day":    "toStartOfDay(occurred_at)",
		"week":   "toStartOfWeek(occurred_at)",
	}[interval]
	if !ok {
		return "", fmt.Errorf("%w: unsupported interval %q", domain.ErrInvalidQuery, interval)
	}
	return expression, nil
}

func metricWhere(tenantID string, period domain.TimeRange, sessionID string) (string, []any) {
	where := "tenant_id=? AND occurred_at>=? AND occurred_at<?"
	args := []any{tenantID, period.From, period.To}
	if sessionID != "" {
		where += " AND session_id=?"
		args = append(args, sessionID)
	}
	return where, args
}

func appendMetricFilter(where string, args []any, column, value string) (string, []any) {
	if value == "" {
		return where, args
	}
	return where + " AND " + column + "=?", append(args, value)
}
