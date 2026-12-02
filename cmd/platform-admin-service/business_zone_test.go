package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A day bucket that starts at 2026-11-06 00:00 in Vietnam is the instant 2026-11-05T17:00:00Z. pgx hands it back in the
// process-local zone; whatever that zone is, every report bucket must serialize as the Vietnamese calendar day.
func TestReportBucketsSerializeInBusinessZoneOnAnyHost(t *testing.T) {
	instant := time.Date(2026, 11, 5, 17, 0, 0, 0, time.UTC)
	const want = `"at":"2026-11-06T00:00:00+07:00"`
	for _, host := range []*time.Location{time.UTC, time.FixedZone("UTC-5", -5*60*60), time.FixedZone("UTC+9", 9*60*60), businessLocation} {
		decoded := instant.In(host) // what the driver returns on a host in this zone
		for name, value := range map[string]any{
			"revenue":  AdminRevenueBucket{At: inBusinessZone(decoded)},
			"signups":  AdminSignupBucket{At: inBusinessZone(decoded)},
			"feedback": FeedbackTrendBucket{At: inBusinessZone(decoded)},
			"funnel":   AdminFunnelBucket{At: inBusinessZone(decoded)},
		} {
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), want) {
				t.Fatalf("%s bucket decoded on host %s serialized as %s, want %s", name, host, raw, want)
			}
		}
		if !inBusinessZone(decoded).Equal(instant) {
			t.Fatalf("conversion must keep the instant on host %s", host)
		}
	}
}

func TestBusinessLocationIsVietnamWithoutDaylightSaving(t *testing.T) {
	for _, at := range []time.Time{
		time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC),
		time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC),
	} {
		if _, offset := at.In(businessLocation).Zone(); offset != 7*60*60 {
			t.Fatalf("business zone offset at %s = %d, want +07:00", at, offset)
		}
	}
}
