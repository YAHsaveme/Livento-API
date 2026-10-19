package main

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func reviewCount(v uint64) *uint64 { return &v }
func reviewPercent(v float64) AnalyticsMetric {
	return AnalyticsMetric{Availability: "available", Value: &v}
}

func reviewGeoSurface(name string, from, to time.Time) AnalyticsGeographySurface {
	return AnalyticsGeographySurface{Source: "trusted_server_coarse_geo", Surface: name, From: from, To: to, Availability: "available", HistoryAvailability: "available", CoverageScope: "observed_events",
		Total: reviewCount(10), Covered: reviewCount(6), Unknown: reviewCount(4), Coverage: reviewPercent(60),
		Regions: []AnalyticsGeoRegion{
			{CountryCode: "VN", RegionCode: "SG", AccuracyClass: "region", Events: 6},
			{CountryCode: "Unknown", RegionCode: "Unknown", AccuracyClass: "unknown", Events: 4},
		},
	}
}

func TestWave5ReviewGeographyMalformedTransport(t *testing.T) {
	now := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	from, to := now.Add(-time.Hour), now
	cases := []struct {
		name   string
		mutate func(*AnalyticsGeographySurface)
	}{
		{"over100", func(s *AnalyticsGeographySurface) { s.Coverage = reviewPercent(101) }},
		{"negative", func(s *AnalyticsGeographySurface) { s.Coverage = reviewPercent(-1) }},
		{"zeroDenominatorNumeric", func(s *AnalyticsGeographySurface) {
			s.Total = reviewCount(0)
			s.Covered = reviewCount(0)
			s.Unknown = reviewCount(0)
			s.Coverage = reviewPercent(0)
			s.Regions = nil
		}},
		{"missingTotal", func(s *AnalyticsGeographySurface) { s.Total = nil }},
		{"missingCovered", func(s *AnalyticsGeographySurface) { s.Covered = nil }},
		{"coveredOverTotal", func(s *AnalyticsGeographySurface) { s.Covered = reviewCount(11) }},
		{"unknownMismatch", func(s *AnalyticsGeographySurface) { s.Unknown = reviewCount(3) }},
		{"coverageMismatch", func(s *AnalyticsGeographySurface) { s.Coverage = reviewPercent(50) }},
		{"regionOverTotal", func(s *AnalyticsGeographySurface) { s.Regions[0].Events = 11 }},
		{"resolvedOverCovered", func(s *AnalyticsGeographySurface) { s.Regions[0].Events = 7 }},
		{"unknownOverEvidence", func(s *AnalyticsGeographySurface) { s.Regions[1].Events = 5 }},
		{"resolvedSumOverCovered", func(s *AnalyticsGeographySurface) {
			s.Regions = []AnalyticsGeoRegion{{CountryCode: "VN", RegionCode: "SG", AccuracyClass: "region", Events: 4}, {CountryCode: "US", RegionCode: "CA", AccuracyClass: "region", Events: 4}}
		}},
		{"unknownSumOverEvidence", func(s *AnalyticsGeographySurface) {
			s.Regions = []AnalyticsGeoRegion{{CountryCode: "VN", RegionCode: "Unknown", AccuracyClass: "country", Events: 3}, {CountryCode: "Unknown", RegionCode: "Unknown", AccuracyClass: "unknown", Events: 3}}
		}},
		{"regionCountOverflow", func(s *AnalyticsGeographySurface) {
			s.Total = reviewCount(math.MaxUint64)
			s.Covered = reviewCount(math.MaxUint64)
			s.Unknown = reviewCount(0)
			s.Coverage = reviewPercent(100)
			s.Regions = []AnalyticsGeoRegion{{RegionCode: "SG", Events: math.MaxUint64}, {RegionCode: "CA", Events: 1}}
		}},
		{"unavailableCoverage", func(s *AnalyticsGeographySurface) {
			s.Availability = "unavailable"
			s.Total = nil
			s.Covered = nil
			s.Unknown = nil
			s.Regions = nil
		}},
		{"unavailableTotal", func(s *AnalyticsGeographySurface) {
			s.Availability = "unavailable"
			s.Covered = nil
			s.Unknown = nil
			s.Regions = nil
			s.Coverage = AnalyticsMetric{Availability: "unavailable"}
		}},
		{"unavailableCovered", func(s *AnalyticsGeographySurface) {
			s.Availability = "unavailable"
			s.Total = nil
			s.Unknown = nil
			s.Regions = nil
			s.Coverage = AnalyticsMetric{Availability: "unavailable"}
		}},
		{"unavailableUnknown", func(s *AnalyticsGeographySurface) {
			s.Availability = "unavailable"
			s.Total = nil
			s.Covered = nil
			s.Regions = nil
			s.Coverage = AnalyticsMetric{Availability: "unavailable"}
		}},
		{"unavailableRegions", func(s *AnalyticsGeographySurface) {
			s.Availability = "unavailable"
			s.Total = nil
			s.Covered = nil
			s.Unknown = nil
			s.Coverage = AnalyticsMetric{Availability: "unavailable"}
		}},
	}
	for _, surface := range []string{"website", "studio"} {
		for _, tc := range cases {
			t.Run(surface+"/"+tc.name, func(t *testing.T) {
				report := AnalyticsGeographyReport{Website: reviewGeoSurface("website", from, to), Studio: reviewGeoSurface("studio", from, to)}
				if surface == "website" {
					tc.mutate(&report.Website)
				} else {
					tc.mutate(&report.Studio)
				}
				secret := strings.Repeat("s", 32)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if err := json.NewEncoder(w).Encode(analyticsEnvelope[AnalyticsGeographyReport]{Success: true, Data: report}); err != nil {
						t.Error(err)
					}
				}))
				defer server.Close()
				client, err := newAnalyticsClient(server.URL, secret, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				got, err := client.Geography(context.Background(), from, to, "day")
				if err != errAnalyticsUnavailable || !reflect.DeepEqual(got, AnalyticsGeographyReport{}) {
					t.Errorf("malformed evidence accepted: err=%v", err)
				}
				c := testConfig()
				h := newHandler(c, &stubRepository{}, func() time.Time { return now }, withAnalytics(client))
				path := adminPrefix + "analytics/geography?from=" + from.Format(time.RFC3339) + "&to=" + to.Format(time.RFC3339)
				w := request(h, http.MethodGet, path, adminToken(t, c))
				if w.Code != 503 || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_ANALYTICS_UNAVAILABLE") ||
					strings.Contains(w.Body.String(), secret) || strings.Contains(w.Body.String(), "region_coverage_percent") || strings.Contains(w.Body.String(), server.URL) {
					t.Errorf("browser must get generic unavailable: status=%d body=%s", w.Code, w.Body.String())
				}
			})
		}
	}
}

func TestWave5ReviewGeographyValidEvidence(t *testing.T) {
	from := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	for _, surface := range []string{"website", "studio"} {
		for _, tc := range []struct {
			name   string
			mutate func(*AnalyticsGeographySurface)
		}{
			{"coarseAndUnknown", func(s *AnalyticsGeographySurface) {}},
			{"top20Subset", func(s *AnalyticsGeographySurface) { s.Regions = s.Regions[:1] }},
			{"optionalUnknown", func(s *AnalyticsGeographySurface) { s.Unknown = nil }},
			{"countryOnlyUnknownRegion", func(s *AnalyticsGeographySurface) {
				s.Regions[1] = AnalyticsGeoRegion{CountryCode: "VN", RegionCode: "Unknown", AccuracyClass: "country", Events: 4}
			}},
			{"zero", func(s *AnalyticsGeographySurface) {
				s.Total = reviewCount(0)
				s.Covered = reviewCount(0)
				s.Unknown = reviewCount(0)
				s.Coverage = AnalyticsMetric{Availability: "unknown", Reason: "empty_denominator"}
				s.Regions = nil
			}},
			{"allUnknown", func(s *AnalyticsGeographySurface) {
				s.Covered = reviewCount(0)
				s.Unknown = reviewCount(10)
				s.Coverage = reviewPercent(0)
				s.Regions = []AnalyticsGeoRegion{{CountryCode: "Unknown", RegionCode: "Unknown", AccuracyClass: "unknown", Events: 10}}
			}},
			{"unavailable", func(s *AnalyticsGeographySurface) {
				s.Availability = "unavailable"
				s.Total = nil
				s.Covered = nil
				s.Unknown = nil
				s.Regions = nil
				s.Coverage = AnalyticsMetric{Availability: "unavailable"}
			}},
			{"unknown", func(s *AnalyticsGeographySurface) {
				s.Availability = "unknown"
				s.Total = nil
				s.Covered = nil
				s.Unknown = nil
				s.Regions = nil
				s.Coverage = AnalyticsMetric{Availability: "unknown"}
			}},
			{"unsupported", func(s *AnalyticsGeographySurface) {
				s.Availability = "unsupported"
				s.Total = nil
				s.Covered = nil
				s.Unknown = nil
				s.Regions = nil
				s.Coverage = AnalyticsMetric{Availability: "unsupported"}
			}},
		} {
			t.Run(surface+"/"+tc.name, func(t *testing.T) {
				s := reviewGeoSurface(surface, from, to)
				tc.mutate(&s)
				if err := validateGeoSurface(s, surface, from, to); err != nil {
					t.Fatalf("legitimate evidence rejected: %v", err)
				}
			})
		}
	}
}

func TestWave5ReviewGeographyNonFiniteCoverage(t *testing.T) {
	from := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	for _, surface := range []string{"website", "studio"} {
		for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
			s := reviewGeoSurface(surface, from, to)
			s.Coverage = reviewPercent(v)
			if err := validateGeoSurface(s, surface, from, to); err != errAnalyticsUnavailable {
				t.Fatalf("nonfinite accepted: %v", err)
			}
		}
	}
}
