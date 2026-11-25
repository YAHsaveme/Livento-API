package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func TestPlatformAdminWebsiteDataQuality(t *testing.T) {
	from, to := m3ReviewWindow()
	repo := &m3ReviewWebRepository{}
	router := m3ReviewRouter(t, m3ReviewSecret(), repo)
	path := "/internal/v1/platform-admin/analytics/data-quality"
	target := path + "?" + m3ReviewQuery(from, to, "day") + "&tenant_id=foreign&site_id=foreign"
	for _, headers := range []map[string]string{nil, {"Authorization": "Bearer " + m3ReviewSecret()}, {m3ReviewSecretHeader: "wrong"}} {
		if rec := m3ReviewGet(router, target, headers); rec.Code != http.StatusUnauthorized {
			t.Errorf("unauthorized request status = %d, want 401", rec.Code)
		}
	}
	headers := map[string]string{m3ReviewSecretHeader: m3ReviewSecret()}
	if rec := m3ReviewGet(router, path, headers); rec.Code != http.StatusBadRequest {
		t.Errorf("missing window status = %d, want 400", rec.Code)
	}
	if len(repo.qualityCalls) != 0 {
		t.Fatalf("invalid request reached source: %+v", repo.qualityCalls)
	}
	rec := m3ReviewGet(router, target, headers)
	if rec.Code != http.StatusOK {
		t.Fatalf("data-quality status = %d: %s", rec.Code, rec.Body.String())
	}
	var envelope struct {
		Success bool
		Data    map[string]map[string]json.RawMessage
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil || !envelope.Success || len(envelope.Data) != 2 {
		t.Fatalf("unexpected envelope: %s (%v)", rec.Body.String(), err)
	}
	for _, name := range []string{"website", "studio"} {
		surface := envelope.Data[name]
		if len(surface) != 13 || string(surface["surface"]) != "\""+name+"\"" || string(surface["coverage_scope"]) != "\"observed_events\"" {
			t.Fatalf("unexpected %s shape: %s", name, rec.Body.String())
		}
		for _, key := range []string{"latest_ingested_event_at", "latest_occurred_event_at", "source_freshness_seconds", "average_ingestion_lag_seconds", "heartbeat_producer_available", "region_coverage_percent", "consented_event_coverage", "duplicate_events", "rejected_events"} {
			var field struct {
				Availability string
				Value        *json.RawMessage
			}
			if err := json.Unmarshal(surface[key], &field); err != nil || field.Value != nil || field.Availability == "" || field.Availability == "available" {
				t.Errorf("%s.%s exposed unsupported evidence: %s", name, key, surface[key])
			}
		}
	}
	if strings.Contains(rec.Body.String(), m3ReviewSite) || strings.Contains(rec.Body.String(), m3ReviewTenant) || strings.Contains(rec.Body.String(), "foreign") {
		t.Fatal("internal scope leaked")
	}
}

func TestPlatformAdminWebsiteDataQualityObservedEvents(t *testing.T) {
	from, to := m3ReviewWindow()
	occurred := from.Add(time.Hour)
	received := occurred.Add(time.Second)
	repo := &m3ReviewWebRepository{quality: domain.WebTrafficQuality{LatestOccurred: &occurred, LatestReceived: &received}}
	router := m3ReviewRouter(t, m3ReviewSecret(), repo)
	target := "/internal/v1/platform-admin/analytics/data-quality?" + m3ReviewQuery(from, to, "week") + "&tenant_id=foreign&site_id=foreign"
	before := time.Now()
	rec := m3ReviewGet(router, target, map[string]string{m3ReviewSecretHeader: m3ReviewSecret()})
	after := time.Now()
	var out struct {
		Data struct {
			Website struct {
				LatestIngested struct {
					Availability string
					Value        *time.Time
				} `json:"latest_ingested_event_at"`
				LatestOccurred struct {
					Availability string
					Value        *time.Time
				} `json:"latest_occurred_event_at"`
				Freshness       m3wMetric `json:"source_freshness_seconds"`
				GeoCoverage     m3wMetric `json:"region_coverage_percent"`
				ConsentCoverage m3wMetric `json:"consented_event_coverage"`
			}
			Studio struct {
				Freshness m3wMetric `json:"source_freshness_seconds"`
			}
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("status %d, body %s, decode %v", rec.Code, rec.Body.String(), err)
	}
	web := out.Data.Website
	if web.LatestIngested.Availability != "available" || web.LatestIngested.Value == nil || !web.LatestIngested.Value.Equal(received) ||
		web.LatestOccurred.Availability != "available" || web.LatestOccurred.Value == nil || !web.LatestOccurred.Value.Equal(occurred) {
		t.Fatalf("source timestamps differ: %s", rec.Body.String())
	}
	metric := web.Freshness
	if metric.Availability != "available" || metric.Value == nil || metric.Source != "first_party_consent" ||
		*metric.Value < before.Sub(received).Seconds() || *metric.Value > after.Sub(received).Seconds() {
		t.Fatalf("wrong freshness: %+v", metric)
	}
	if web.GeoCoverage.Availability != "unknown" || web.GeoCoverage.Value != nil ||
		web.ConsentCoverage.Availability != "unsupported" || web.ConsentCoverage.Value != nil ||
		out.Data.Studio.Freshness.Availability != "unknown" || out.Data.Studio.Freshness.Value != nil {
		t.Fatalf("unsupported evidence: %s", rec.Body.String())
	}
	want := m3ReviewReportCall{m3ReviewTenant, m3ReviewSite, domain.TimeRange{From: from, To: to, Bucket: "week"}}
	if len(repo.qualityCalls) != 1 || repo.qualityCalls[0] != want || len(repo.calls) != 0 {
		t.Fatalf("unexpected source reads: %+v reports: %+v", repo.qualityCalls, repo.calls)
	}
}
