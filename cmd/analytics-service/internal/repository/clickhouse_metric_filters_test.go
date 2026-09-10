package repository

import (
	"errors"
	"testing"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func TestMetricBucketExpressionUsesWhitelist(t *testing.T) {
	for _, interval := range []string{"minute", "5m", "15m", "hour", "day", "week"} {
		if expression, err := metricBucketExpression(interval); err != nil || expression == "" {
			t.Fatalf("interval %q expression=%q err=%v", interval, expression, err)
		}
	}
	if _, err := metricBucketExpression("day); DROP TABLE raw_events;--"); !errors.Is(err, domain.ErrInvalidQuery) {
		t.Fatalf("error = %v", err)
	}
}
