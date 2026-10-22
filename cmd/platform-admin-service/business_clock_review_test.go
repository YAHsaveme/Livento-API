package main

import (
	"net/url"
	"testing"
	"time"
)

func TestWave5ReviewBusinessClockSkewBeforeTruncation(t *testing.T) {
	now := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	from := now.Add(-time.Hour).Add(123456789 * time.Nanosecond)
	for _, tc := range []struct {
		name  string
		skew  time.Duration
		valid bool
	}{
		{"now", 0, true},
		{"59s", 59 * time.Second, true},
		{"1m", time.Minute, true},
		{"over1m", time.Minute + time.Nanosecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			to := now.Add(tc.skew)
			values := url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}
			q, err := parseBusinessQuery(values, now)
			if (err == nil) != tc.valid {
				t.Fatalf("skew=%s valid=%t err=%v admitted_to=%s", tc.skew, tc.valid, err, q.To.Format(time.RFC3339Nano))
			}
			if tc.valid && (!q.From.Equal(now.Add(-time.Hour).Add(123456*time.Microsecond)) || !q.To.Equal(to)) {
				t.Fatalf("admitted business timestamps lost microsecond precision contract: from=%s to=%s", q.From, q.To)
			}
		})
	}
}
