package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

type metricsRepositoryStub struct {
	viewerQuery  domain.ViewerQuery
	latencyQuery domain.LatencyQuery
	costQuery    domain.CostQuery
	cost         domain.CostAggregate
	buckets      []domain.CostBucket
	groups       []domain.CostGroup
	viewer       domain.ViewerSummary
	latency      domain.LatencySummary
}

func (r *metricsRepositoryStub) ViewerMetrics(_ context.Context, _ string, query domain.ViewerQuery) (domain.ViewerSummary, []domain.ViewerPoint, error) {
	r.viewerQuery = query
	return r.viewer, nil, nil
}

func (r *metricsRepositoryStub) LatencyMetrics(_ context.Context, _ string, query domain.LatencyQuery) (domain.LatencySummary, []domain.LatencyPoint, error) {
	r.latencyQuery = query
	return r.latency, nil, nil
}

func (r *metricsRepositoryStub) CostMetrics(_ context.Context, _ string, query domain.CostQuery) (domain.CostAggregate, []domain.CostBucket, []domain.CostGroup, error) {
	r.costQuery = query
	return r.cost, r.buckets, r.groups, nil
}

func TestMetricsServiceBuildsExactCumulativeCost(t *testing.T) {
	now := time.Date(2026, 7, 11, 12, 0, 0, 0, time.UTC)
	repository := &metricsRepositoryStub{
		cost: domain.CostAggregate{TotalMicros: 1_500_001, EventCount: 2},
		buckets: []domain.CostBucket{
			{Timestamp: now.Add(-time.Hour), CostMicros: 1_000_000, EventCount: 1},
			{Timestamp: now, CostMicros: 500_001, EventCount: 1},
		},
		groups: []domain.CostGroup{{Key: "openai", CostMicros: 1_500_001, EventCount: 2}},
	}
	service := NewMetricsService(repository, time.Second)
	report, err := service.Cost(context.Background(), "tenant-1", domain.CostQuery{
		Period: domain.TimeRange{From: now.Add(-24 * time.Hour), To: now.Add(time.Hour)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.Summary.TotalCostUSD != "1.500001" || report.Summary.AverageCostPerEventUSD != "0.750000" {
		t.Fatalf("summary = %#v", report.Summary)
	}
	if len(report.Points) != 2 || report.Points[1].CumulativeCostUSD != "1.500001" {
		t.Fatalf("points = %#v", report.Points)
	}
	if repository.costQuery.GroupBy != "provider" || repository.costQuery.Interval != "day" {
		t.Fatalf("normalized query = %#v", repository.costQuery)
	}
}

func TestMetricsServiceRejectsUntrustedDimensions(t *testing.T) {
	now := time.Now().UTC()
	service := NewMetricsService(&metricsRepositoryStub{}, time.Second)
	_, err := service.Cost(context.Background(), "tenant-1", domain.CostQuery{
		Period: domain.TimeRange{From: now.Add(-time.Hour), To: now}, GroupBy: "provider); DROP TABLE usage_events;--",
	})
	if !errors.Is(err, domain.ErrInvalidQuery) {
		t.Fatalf("error = %v", err)
	}
	_, err = service.Viewers(context.Background(), "tenant-1", domain.ViewerQuery{
		Period: domain.TimeRange{From: now.Add(-time.Hour), To: now}, Interval: "1 second",
	})
	if !errors.Is(err, domain.ErrInvalidQuery) {
		t.Fatalf("viewer error = %v", err)
	}
}

func TestMetricsServiceNormalizesViewerAndLatencyFilters(t *testing.T) {
	now := time.Now().UTC()
	repository := &metricsRepositoryStub{}
	service := NewMetricsService(repository, time.Second)
	period := domain.TimeRange{From: now.Add(-time.Hour), To: now}
	viewerReport, err := service.Viewers(context.Background(), "tenant-1", domain.ViewerQuery{Period: period, Platform: " TikTok "})
	if err != nil {
		t.Fatal(err)
	}
	if viewerReport.Source != "platform_snapshot" || repository.viewerQuery.Platform != "tiktok" || repository.viewerQuery.Interval != "5m" {
		t.Fatalf("viewer report/query = %#v / %#v", viewerReport, repository.viewerQuery)
	}
	latencyReport, err := service.Latency(context.Background(), "tenant-1", domain.LatencyQuery{Period: period, ModelID: " model-1 "})
	if err != nil {
		t.Fatal(err)
	}
	if latencyReport.Unit != "milliseconds" || repository.latencyQuery.ModelID != "model-1" || repository.latencyQuery.Interval != "hour" {
		t.Fatalf("latency report/query = %#v / %#v", latencyReport, repository.latencyQuery)
	}
}

func TestMetricsServiceNormalizesNonFiniteEmptyAggregates(t *testing.T) {
	now := time.Now().UTC()
	repository := &metricsRepositoryStub{
		viewer: domain.ViewerSummary{AverageViewers: math.NaN()},
		latency: domain.LatencySummary{
			AverageMS: math.NaN(),
			P50MS:     math.Inf(1),
			P90MS:     math.Inf(-1),
			P95MS:     math.NaN(),
			P99MS:     math.NaN(),
		},
	}
	service := NewMetricsService(repository, time.Second)
	period := domain.TimeRange{From: now.Add(-time.Hour), To: now}

	viewers, err := service.Viewers(context.Background(), "tenant-1", domain.ViewerQuery{Period: period})
	if err != nil {
		t.Fatal(err)
	}
	latency, err := service.Latency(context.Background(), "tenant-1", domain.LatencyQuery{Period: period})
	if err != nil {
		t.Fatal(err)
	}
	if viewers.Summary.AverageViewers != 0 ||
		latency.Summary.AverageMS != 0 ||
		latency.Summary.P50MS != 0 ||
		latency.Summary.P90MS != 0 ||
		latency.Summary.P95MS != 0 ||
		latency.Summary.P99MS != 0 {
		t.Fatalf("non-finite metrics were not normalized: viewers=%#v latency=%#v", viewers.Summary, latency.Summary)
	}
	if _, err := json.Marshal(map[string]any{"viewers": viewers, "latency": latency}); err != nil {
		t.Fatalf("reports must be JSON serializable: %v", err)
	}
}
