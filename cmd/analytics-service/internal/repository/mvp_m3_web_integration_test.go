//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	analyticsmigration "github.com/livento/livento/cmd/analytics-service/migrations"
)

// Same build tag, driver, DSN, migrator and disposable tenant convention as
// clickhouse_integration_test.go. No Docker/container/custom DB harness.
func TestMVPM3ClickHouseWebReplayAndHCMDayBoundary(t *testing.T) {
	dsn := os.Getenv("CLICKHOUSE_TEST_DSN")
	if dsn == "" {
		t.Skip("CLICKHOUSE_TEST_DSN is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, err := sql.Open("clickhouse", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := analyticsmigration.New(db, analyticsmigration.Options{}).Up(ctx); err != nil {
		t.Fatal(err)
	}
	tenant := fmt.Sprintf("integration-m3-web-%d", time.Now().UnixNano())
	defer func() {
		if _, err := db.ExecContext(context.Background(), "ALTER TABLE web_traffic_events DELETE WHERE tenant_id = ? SETTINGS mutations_sync = 1", tenant); err != nil {
			t.Logf("cleanup fixture tenant: %v", err)
		}
	}()
	// Use a recent local midnight so the existing retention TTL cannot erase
	// fixtures. 16:59:59Z is the prior HCM day; 17:00:00Z starts the next day.
	now := time.Now().UTC()
	boundary := time.Date(now.Year(), now.Month(), now.Day(), 17, 0, 0, 0, time.UTC).Add(-24 * time.Hour)
	base := domain.WebTrafficEvent{TenantID: tenant, SiteID: "livento-web", EventType: "page_view", VisitorIDHash: strings.Repeat("a", 64),
		EventID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1", SessionID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb1",
		Path: "/", DeviceClass: "desktop", OccurredAt: boundary.Add(-time.Second), ReceivedAt: now, IngestionVersion: 1,
		UTMSource: "newsletter", UTMMedium: "email", UTMCampaign: "AutumnLaunch"}
	second := base
	second.EventID, second.SessionID, second.OccurredAt = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb2", boundary
	third := second
	third.EventID, third.VisitorIDHash = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa3", strings.Repeat("b", 64)
	// A foreign site with the same visitor/session IDs must not inflate this site.
	foreign := third
	foreign.SiteID, foreign.EventID = "other-site", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa4"
	foreign.ReceivedAt = now.Add(time.Minute)
	repo := NewClickHouseRepository(db)
	events := []domain.WebTrafficEvent{base, second, third, foreign}
	for replay := 0; replay < 2; replay++ {
		for i := range events {
			events[i].IngestionVersion = uint64(replay + 1)
		}
		if err := repo.WriteWebTrafficEvents(ctx, events); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("UTM_persistence_readback", func(t *testing.T) {
		// The existing event domain exposes these fields, but the aggregate report
		// does not. Read only this fixture's stored row; do not add attribution.
		var source, medium, campaign string
		err := db.QueryRowContext(ctx, `SELECT utm_source,utm_medium,utm_campaign
FROM web_traffic_events FINAL WHERE tenant_id=? AND site_id=? AND event_id=?`, tenant, base.SiteID, base.EventID).Scan(&source, &medium, &campaign)
		if err != nil {
			t.Fatal(err)
		}
		if source != base.UTMSource || medium != base.UTMMedium || campaign != base.UTMCampaign {
			t.Fatalf("UTM labels failed repository round-trip")
		}
	})
	period := domain.TimeRange{From: boundary.Add(-24 * time.Hour), To: boundary.Add(24 * time.Hour)}
	out, err := repo.WebTrafficReport(ctx, tenant, "livento-web", period)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("replay_distinct_population_units", func(t *testing.T) {
		if out.Summary.PageViews != 3 || out.Summary.UniqueVisitors != 2 || out.Summary.Sessions != 2 || out.Summary.ReturningVisitors != 1 || out.Summary.AverageSessionsPerVisitor == nil || *out.Summary.AverageSessionsPerVisitor != 1 {
			t.Fatalf("replay/site or visitor/session inflation: %+v", out.Summary)
		}
	})
	t.Run("HCM_midnight", func(t *testing.T) {
		if len(out.Points) != 2 {
			t.Fatalf("events across HCM midnight collapsed to %d points: %+v", len(out.Points), out.Points)
		}
		if !out.Points[0].Timestamp.Equal(boundary.Add(-24*time.Hour)) || !out.Points[1].Timestamp.Equal(boundary) || out.Points[0].PageViews != 1 || out.Points[1].PageViews != 2 {
			t.Fatalf("HCM bucket labels/counts: %+v", out.Points)
		}
	})
	t.Run("half_open_range", func(t *testing.T) {
		got, err := repo.WebTrafficReport(ctx, tenant, "livento-web", domain.TimeRange{From: period.From, To: boundary})
		if err != nil || got.Summary.PageViews != 1 {
			t.Fatalf("exclusive upper boundary: %+v err=%v", got.Summary, err)
		}
	})

	t.Run("website_quality", func(t *testing.T) {
		window := domain.TimeRange{From: base.OccurredAt.Add(time.Nanosecond), To: boundary.Add(time.Nanosecond)}
		got, err := repo.WebTrafficQuality(ctx, tenant, base.SiteID, window)
		if err != nil || got.LatestOccurred == nil || !got.LatestOccurred.Equal(boundary) ||
			got.LatestReceived == nil || !got.LatestReceived.Equal(now.Truncate(time.Millisecond)) {
			t.Fatalf("website source evidence: %+v err=%v", got, err)
		}
		window.To = boundary
		got, err = repo.WebTrafficQuality(ctx, tenant, base.SiteID, window)
		if err != nil || got.LatestOccurred != nil || got.LatestReceived != nil {
			t.Fatalf("empty half-open window: %+v err=%v", got, err)
		}
	})

	t.Run("fractional_bounds_agree_across_readers", func(t *testing.T) {
		at := base
		at.SiteID, at.OccurredAt = "fractional-window", boundary
		middle := second
		middle.SiteID, middle.OccurredAt = at.SiteID, boundary.Add(time.Millisecond)
		end := third
		end.SiteID, end.OccurredAt = at.SiteID, boundary.Add(time.Second)
		other := middle
		other.TenantID = tenant + "-other"
		other.ReceivedAt = now.Add(time.Minute)
		defer func() {
			if _, err := db.ExecContext(ctx, "ALTER TABLE web_traffic_events DELETE WHERE tenant_id = ? SETTINGS mutations_sync = 1", other.TenantID); err != nil {
				t.Errorf("cleanup second fixture tenant: %v", err)
			}
		}()
		if err := repo.WriteWebTrafficEvents(ctx, []domain.WebTrafficEvent{at, middle, end, other}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name     string
			from, to time.Time
			want     domain.WebTrafficEvent
		}{
			{"first_nanosecond", boundary, boundary.Add(time.Nanosecond), at},
			{"rest_of_second", boundary.Add(time.Nanosecond), boundary.Add(time.Second), middle},
		} {
			t.Run(tc.name, func(t *testing.T) {
				period := domain.TimeRange{From: tc.from, To: tc.to}
				quality, err := repo.WebTrafficQuality(ctx, tenant, at.SiteID, period)
				if err != nil || quality.LatestOccurred == nil || !quality.LatestOccurred.Equal(tc.want.OccurredAt) ||
					quality.LatestReceived == nil || !quality.LatestReceived.Equal(tc.want.ReceivedAt.Truncate(time.Millisecond)) {
					t.Fatalf("quality = %+v, err = %v", quality, err)
				}
				report, err := repo.WebTrafficReport(ctx, tenant, at.SiteID, period)
				if err != nil || report.Summary.PageViews != 1 || report.Summary.Sessions != 1 ||
					report.Summary.ReturningVisitors != 0 || len(report.Points) != 1 || report.Points[0].PageViews != 1 ||
					len(report.TopPages) != 1 || report.TopPages[0].PageViews != 1 ||
					len(report.Frequency) != 1 || report.Frequency[0].Visitors != 1 {
					t.Fatalf("report = %+v, err = %v", report, err)
				}
			})
		}
	})

	// Upcoming boundaries keep both sides inside raw retention, even near New
	// Year. Only isolated fixture sites are used; no database TTL/schema changes.
	loc, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		t.Fatal(err)
	}
	localNow := now.In(loc)
	midnight := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	nextMonday := midnight.AddDate(0, 0, 7-(int(midnight.Weekday())+6)%7)
	nextMonth := time.Date(localNow.Year(), localNow.Month()+1, 1, 0, 0, 0, 0, loc)
	nextYear := time.Date(localNow.Year()+1, time.January, 1, 0, 0, 0, 0, loc)
	for _, tc := range []struct {
		bucket   string
		boundary time.Time
		previous time.Time
	}{
		{"week", nextMonday, nextMonday.AddDate(0, 0, -7)},
		{"month", nextMonth, nextMonth.AddDate(0, -1, 0)},
		{"year", nextYear, nextYear.AddDate(-1, 0, 0)},
	} {
		t.Run("HCM_"+tc.bucket+"_boundary", func(t *testing.T) {
			before := base
			before.SiteID = "calendar-" + tc.bucket
			before.OccurredAt = tc.boundary.Add(-time.Second).UTC()
			after := before
			after.EventID, after.SessionID, after.OccurredAt = second.EventID, second.SessionID, tc.boundary.UTC()
			last := after
			last.EventID, last.OccurredAt = third.EventID, tc.boundary.Add(time.Second).UTC()
			fixtures := []domain.WebTrafficEvent{before, after, last}
			for replay := 0; replay < 2; replay++ {
				for i := range fixtures {
					fixtures[i].IngestionVersion = uint64(replay + 1)
				}
				if err := repo.WriteWebTrafficEvents(ctx, fixtures); err != nil {
					t.Fatal(err)
				}
			}
			period := domain.TimeRange{From: before.OccurredAt, To: last.OccurredAt.Add(time.Second), Bucket: tc.bucket}
			out, err := repo.WebTrafficReport(ctx, tenant, before.SiteID, period)
			if err != nil {
				t.Fatal(err)
			}
			if out.Bucket != tc.bucket || out.TimeZone != "Asia/Ho_Chi_Minh" || len(out.Points) != 2 {
				t.Fatalf("calendar metadata/point count: %+v", out)
			}
			for i, want := range []struct {
				label time.Time
				views uint64
			}{{tc.previous, 1}, {tc.boundary, 2}} {
				point := out.Points[i]
				if !point.Timestamp.Equal(want.label) || point.PageViews != want.views || point.UniqueVisitors != 1 || point.Sessions != 1 {
					t.Errorf("bucket %d: got %+v want label=%s views=%d visitor/session=1", i, point, want.label, want.views)
				}
			}
			if out.Summary.PageViews != 3 || out.Summary.UniqueVisitors != 1 || out.Summary.Sessions != 2 {
				t.Errorf("global distincts summed across buckets or replay inflated counts: %+v", out.Summary)
			}
			period.To = tc.boundary.UTC()
			clipped, err := repo.WebTrafficReport(ctx, tenant, before.SiteID, period)
			if err != nil || clipped.Summary.PageViews != 1 || len(clipped.Points) != 1 {
				t.Fatalf("half-open %s boundary: %+v err=%v", tc.bucket, clipped, err)
			}
		})
	}
}
