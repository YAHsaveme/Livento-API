package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestMVPM2DashboardWindowAndGenericErrors(t *testing.T) {
	for _, tc := range []struct {
		name, raw, code, outcome string
		status, reads            int
		readErr                  error
	}{
		{"official_61_day_request", "from=2026-04-01T00:00:00Z&to=2026-06-01T00:00:00Z&limit=25", "PLATFORM_ADMIN_INVALID_QUERY", "invalid_request", 400, 0, nil},
		{"valid_31_day_request", "from=2026-05-01T00:00:00Z&to=2026-06-01T00:00:00Z&limit=25", "", "allowed", 200, 1, nil},
		{"malformed_private_input", "from=PRIVATE_CONTACT@example.invalid", "PLATFORM_ADMIN_INVALID_QUERY", "invalid_request", 400, 0, nil},
		{"private_database_error", "from=2026-05-01T00:00:00Z&to=2026-06-01T00:00:00Z", "PLATFORM_ADMIN_DATA_UNAVAILABLE", "allowed", 503, 1, errors.New("PRIVATE_PROVIDER SELECT secret FROM private_table")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testConfig()
			s := &stubRepository{errorRead: tc.readErr}
			w := request(newHandler(c, s, func() time.Time { return fixtureNow }), "GET", adminPrefix+"dashboard?"+tc.raw, adminToken(t, c))
			if w.Code != tc.status || s.reads != tc.reads || strings.Contains(w.Body.String(), "PRIVATE_") {
				t.Fatalf("status=%d reads=%d; response must be bounded and generic", w.Code, s.reads)
			}
			if len(s.audits) == 0 || s.audits[0].Outcome != tc.outcome || s.audits[0].Route != "dashboard" || (s.audits[0].Query == nil) != (tc.outcome == "invalid_request") {
				t.Fatal("dashboard lost normalized audit scope or invalid-request privacy")
			}
			if tc.code != "" {
				var body struct {
					Error struct{ Code, Message string }
				}
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error.Code != tc.code || body.Error.Message != "Không thể tải dữ liệu quản trị hệ thống." {
					t.Fatal("dashboard exposed a non-generic error")
				}
			}
		})
	}
}
