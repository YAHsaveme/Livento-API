package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func m3Unknown() AnalyticsMetric {
	return AnalyticsMetric{Availability: "unknown", Reason: "producer_missing"}
}
func m3Number(n float64) AnalyticsMetric {
	return AnalyticsMetric{Availability: "available", Value: &n}
}

func m3Summary(surface string, from, to time.Time) AnalyticsSummary {
	population := "consented_visitor_ids"
	if surface == "studio" {
		population = "consented_workspace_user_pairs"
	}
	return AnalyticsSummary{Surface: surface, Population: population, From: from, To: to, Now: to,
		Users: m3Number(2), Sessions: m3Number(3), SessionsPerUser: m3Number(1.5),
		AverageEngagedSeconds: m3Unknown(), ActiveNow: m3Unknown(), Active30m: m3Unknown(),
		DAU: m3Unknown(), WAU: m3Unknown(), MAU: m3Unknown(),
		TopRoutes: AnalyticsRanking{Availability: "unknown"}, TopFeatures: AnalyticsRanking{Availability: "unknown"},
		RetentionD7: AnalyticsRetention{Availability: "unknown"}}
}

type m3AnalyticsStub struct {
	analyticsStub
	reports map[string]AnalyticsSurfaceReport
}

func (s *m3AnalyticsStub) Surface(_ context.Context, surface string, _, _ time.Time, _ string) (AnalyticsSurfaceReport, error) {
	s.calls = append(s.calls, surface)
	return s.reports[surface], nil
}

func TestMVPM3BridgeKeepsPopulationValuesSeparate(t *testing.T) {
	now := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
	stub := &m3AnalyticsStub{reports: map[string]AnalyticsSurfaceReport{}}
	for _, surface := range []string{"web", "studio"} {
		name, users := "website", 7.0
		if surface == "studio" {
			name, users = "studio", 3
		}
		s := m3Summary(name, now.Add(-24*time.Hour), now)
		s.Users = m3Number(users)
		stub.reports[surface] = AnalyticsSurfaceReport{TimeZone: businessTimeZone, Bucket: "day", Summary: s}
	}
	c := testConfig()
	h := newHandler(c, &stubRepository{}, func() time.Time { return now }, withAnalytics(stub))
	for _, tc := range []struct {
		surface, population string
		users               float64
	}{
		{"web", "consented_visitor_ids", 7}, {"studio", "consented_workspace_user_pairs", 3},
	} {
		t.Run(tc.surface, func(t *testing.T) {
			w := request(h, http.MethodGet, adminPrefix+"analytics/"+tc.surface, adminToken(t, c))
			var out AnalyticsSurfaceReport
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
				t.Fatalf("response=%d %s", w.Code, w.Body.String())
			}
			if out.Summary.Population != tc.population || out.Summary.Users.Value == nil || *out.Summary.Users.Value != tc.users {
				t.Errorf("surface populations were relabeled or summed: %+v", out.Summary)
			}
		})
	}
}

func TestMVPM3SummaryRejectsWrongPopulation(t *testing.T) {
	to := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
	for _, surface := range []string{"website", "studio"} {
		t.Run(surface, func(t *testing.T) {
			s := m3Summary(surface, to.Add(-time.Hour), to)
			s.Population = "canonical_accounts_plus_website_and_studio"
			if validateSummary(s, surface, s.From, s.To) == nil {
				t.Fatal("numeric mixed population accepted; bridge must not relabel it as consented users")
			}
		})
	}
}

func TestMVPM3DurationRejectsUnboundedOrUncoveredEvidence(t *testing.T) {
	to := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
	for _, surface := range []string{"website", "studio"} {
		for _, seconds := range []float64{0, 30, 3601} {
			t.Run(surface+"/"+time.Duration(seconds*float64(time.Second)).String(), func(t *testing.T) {
				s := m3Summary(surface, to.Add(-time.Hour), to)
				// Neither heartbeat interval bounds nor session coverage accompanies
				// this number; 3601 also exceeds the entire one-hour report window.
				s.AverageEngagedSeconds = m3Number(seconds)
				if validateSummary(s, surface, s.From, s.To) == nil {
					t.Fatal("duration accepted without bounded producer/coverage evidence")
				}
			})
		}
	}
}

func TestMVPM3GeographyRejectsPreciseOrUntrustedResolution(t *testing.T) {
	from := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	for _, accuracy := range []string{"street", "precise", "client_supplied", "unknown"} {
		t.Run(accuracy, func(t *testing.T) {
			s := reviewGeoSurface("website", from, from.Add(24*time.Hour))
			s.Regions[0].AccuracyClass = accuracy
			if validateGeoSurface(s, "website", s.From, s.To) == nil {
				t.Fatalf("resolved region accepted with %q accuracy; unresolved must remain Unknown", accuracy)
			}
		})
	}
}

// No new endpoint/harness: exercise the existing internal client using typed
// upstream reports. These are wire-validation regressions, not proof of an
// event aggregation producer (which is absent at the M2 checkpoint).
func m3SurfaceClient(t *testing.T, report AnalyticsSurfaceReport) *analyticsClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analyticsEnvelope[AnalyticsSurfaceReport]{Success: true, Data: report})
	}))
	t.Cleanup(server.Close)
	c, err := newAnalyticsClient(server.URL, strings.Repeat("s", 32), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMVPM3HCMCalendarBoundaryLabels(t *testing.T) {
	// Each boundary is local midnight, represented in UTC. A label may precede
	// from; the UTC-midnight alternative is not an HCM business bucket.
	for _, tc := range []struct{ bucket, before, boundary, wrong string }{
		{"day", "2026-10-17T16:59:59Z", "2026-10-17T17:00:00Z", "2026-10-18T00:00:00Z"},
		{"week", "2026-10-18T16:59:59Z", "2026-10-18T17:00:00Z", "2026-10-17T17:00:00Z"}, // Sunday -> Monday
		{"month", "2026-10-31T16:59:59Z", "2026-10-31T17:00:00Z", "2026-11-01T00:00:00Z"},
		{"year", "2026-12-31T16:59:59Z", "2026-12-31T17:00:00Z", "2027-01-01T00:00:00Z"},
	} {
		t.Run(tc.bucket, func(t *testing.T) {
			parse := func(s string) time.Time {
				v, err := time.Parse(time.RFC3339, s)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
			from, boundary := parse(tc.before), parse(tc.boundary)
			to := boundary.Add(25 * time.Hour)
			for _, label := range []string{tc.boundary, tc.wrong} {
				report := AnalyticsSurfaceReport{TimeZone: businessTimeZone, Bucket: tc.bucket, Summary: m3Summary("website", from, to),
					Series: AnalyticsSeries{Availability: "available", Bucket: tc.bucket, Points: []AnalyticsPoint{{Timestamp: parse(label), Users: 1, Sessions: 1, Events: 1}}}}
				_, err := m3SurfaceClient(t, report).Surface(context.Background(), "web", from, to, tc.bucket)
				if label == tc.boundary && err != nil {
					t.Errorf("valid HCM boundary rejected: %v", err)
				}
				if label == tc.wrong && err == nil {
					t.Errorf("non-HCM/Monday boundary %s accepted", label)
				}
			}
		})
	}
}

func TestMVPM3ActiveNowWithoutHeartbeatEvidenceCannotBeNumeric(t *testing.T) {
	to := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
	// Event-level TTL vectors are in the contract test. This specifically checks
	// the existing validator, whose wire type has no last_seen/TTL evidence.
	for _, surface := range []string{"website", "studio"} {
		for _, count := range []float64{0, 1} {
			t.Run(surface+"/"+time.Duration(count).String(), func(t *testing.T) {
				s := m3Summary(surface, to.Add(-time.Hour), to)
				s.ActiveNow = m3Number(count)
				if validateSummary(s, surface, s.From, s.To) == nil {
					t.Fatal("active-now accepted without heartbeat source, population TTL, or freshness evidence")
				}
			})
		}
	}
}

func TestMVPM3RealtimeRejectsStaleSnapshot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(analyticsEnvelope[AnalyticsRealtimeReport]{Success: true, Data: AnalyticsRealtimeReport{
			Now: time.Now().UTC().Add(-time.Hour), StudioPopulation: "consented_workspace_user_pairs",
			WebsiteActive5m: m3Number(1), WebsiteActive30m: m3Number(1), StudioOnline2m: m3Number(1),
		}})
	}))
	defer server.Close()
	c, err := newAnalyticsClient(server.URL, strings.Repeat("s", 32), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Realtime(context.Background()); err == nil {
		t.Fatal("one-hour-old active-now snapshot accepted as current")
	}
}

func TestMVPM3ConsultationAndDeferredAttributionStayAbsent(t *testing.T) {
	// Reuse the canonical two-stage behavior, including existing zero-denominator
	// and invalid-order regressions in signup_payment_test.go; no fake extra stages.
	for _, out := range []AdminSignupPaymentFunnel{signupPaymentMeasurements(10, 4, 0, nil), unavailableSignupPayment("unsupported", "no_canonical_link")} {
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"consultation_requested", "TOFU", "MOFU", "BOFU", "first_touch", "last_touch", "multi_touch", "utm_content", "utm_term"} {
			if strings.Contains(string(raw), forbidden) {
				t.Errorf("unproduced/deferred stage or attribution leaked: %s", forbidden)
			}
		}
		if out.Identity != "canonical_user_id_not_website_session_or_workspace" {
			t.Errorf("canonical user cohort mislabeled: %s", out.Identity)
		}
	}
}

func TestMVPM3AdjacentRatesUsePreviousSupportedStage(t *testing.T) {
	// Reuse production observedRate, not a test implementation of division.
	// These are already-linked, mature fixture populations. Actual lifecycle
	// assembly/link coverage is a separate missing producer contract.
	for _, tc := range []struct {
		from, to         string
		previous, next   int64
		conversion, drop float64
	}{
		{"visit", "signup", 100, 40, 40, 60},
		{"signup", "first_successful_live", 40, 20, 50, 50},
		{"first_successful_live", "first_paid", 20, 10, 50, 50},
		{"first_paid", "week_4_retained", 10, 2, 20, 80},
	} {
		t.Run(tc.from+"/"+tc.to, func(t *testing.T) {
			cr := observedRate(tc.next, tc.previous, "linked_adjacent_stage_cohort")
			drop := observedRate(tc.previous-tc.next, tc.previous, "linked_adjacent_stage_dropoff")
			if cr.Value == nil || *cr.Value != tc.conversion || cr.Denominator == nil || *cr.Denominator != tc.previous || cr.Numerator == nil || *cr.Numerator != tc.next ||
				drop.Value == nil || *drop.Value != tc.drop || drop.Denominator == nil || *drop.Denominator != tc.previous {
				t.Fatalf("adjacent denominator lost: CR=%+v drop=%+v", cr, drop)
			}
			for _, counts := range [][2]int64{{0, 0}, {tc.previous, tc.previous + 1}} {
				rate := observedRate(counts[1], counts[0], "invalid_or_empty_adjacent_cohort")
				if rate.Value != nil || rate.Availability != "unknown" {
					t.Fatalf("zero/nonmonotone stage fabricated rate: %+v", rate)
				}
			}
		})
	}
}
