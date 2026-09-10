package usecase

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

const (
	defaultViewerInterval  = "5m"
	defaultLatencyInterval = "hour"
	defaultCostInterval    = "day"
)

var supportedIntervals = map[string]struct{}{
	"minute": {}, "5m": {}, "15m": {}, "hour": {}, "day": {}, "week": {},
}

type MetricsService struct {
	repository domain.MetricsRepository
	timeout    time.Duration
}

func NewMetricsService(repository domain.MetricsRepository, timeout time.Duration) *MetricsService {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return &MetricsService{repository: repository, timeout: timeout}
}

func (s *MetricsService) Viewers(ctx context.Context, tenantID string, query domain.ViewerQuery) (domain.ViewerReport, error) {
	query.Interval = normalizedInterval(query.Interval, defaultViewerInterval)
	query.SessionID = strings.TrimSpace(query.SessionID)
	query.Platform = strings.ToLower(strings.TrimSpace(query.Platform))
	if err := validateMetricQuery(tenantID, query.Period, query.Interval); err != nil {
		return domain.ViewerReport{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	summary, points, err := s.repository.ViewerMetrics(ctx, strings.TrimSpace(tenantID), query)
	if err != nil {
		return domain.ViewerReport{}, fmt.Errorf("query viewer metrics: %w", err)
	}
	if points == nil {
		points = []domain.ViewerPoint{}
	}
	summary.AverageViewers = finiteOrZero(summary.AverageViewers)
	return domain.ViewerReport{
		From: query.Period.From, To: query.Period.To, Interval: query.Interval,
		SessionID: query.SessionID, Platform: query.Platform, Source: "platform_snapshot",
		Summary: summary, Points: points,
	}, nil
}

func (s *MetricsService) Latency(ctx context.Context, tenantID string, query domain.LatencyQuery) (domain.LatencyReport, error) {
	query.Interval = normalizedInterval(query.Interval, defaultLatencyInterval)
	query.SessionID = strings.TrimSpace(query.SessionID)
	query.ModelID = strings.TrimSpace(query.ModelID)
	if err := validateMetricQuery(tenantID, query.Period, query.Interval); err != nil {
		return domain.LatencyReport{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	summary, points, err := s.repository.LatencyMetrics(ctx, strings.TrimSpace(tenantID), query)
	if err != nil {
		return domain.LatencyReport{}, fmt.Errorf("query latency metrics: %w", err)
	}
	if points == nil {
		points = []domain.LatencyPoint{}
	}
	summary.AverageMS = finiteOrZero(summary.AverageMS)
	summary.P50MS = finiteOrZero(summary.P50MS)
	summary.P90MS = finiteOrZero(summary.P90MS)
	summary.P95MS = finiteOrZero(summary.P95MS)
	summary.P99MS = finiteOrZero(summary.P99MS)
	return domain.LatencyReport{
		From: query.Period.From, To: query.Period.To, Interval: query.Interval,
		SessionID: query.SessionID, ModelID: query.ModelID, Scope: "ai", Unit: "milliseconds",
		Summary: summary, Points: points,
	}, nil
}

func (s *MetricsService) Cost(ctx context.Context, tenantID string, query domain.CostQuery) (domain.CostReport, error) {
	query.Interval = normalizedInterval(query.Interval, defaultCostInterval)
	query.SessionID = strings.TrimSpace(query.SessionID)
	query.GroupBy = strings.ToLower(strings.TrimSpace(query.GroupBy))
	if query.GroupBy == "" {
		query.GroupBy = "provider"
	}
	if query.GroupBy != "provider" && query.GroupBy != "model" {
		return domain.CostReport{}, fmt.Errorf("%w: unsupported cost group_by %q", domain.ErrInvalidQuery, query.GroupBy)
	}
	if err := validateMetricQuery(tenantID, query.Period, query.Interval); err != nil {
		return domain.CostReport{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	aggregate, buckets, groups, err := s.repository.CostMetrics(ctx, strings.TrimSpace(tenantID), query)
	if err != nil {
		return domain.CostReport{}, fmt.Errorf("query cost metrics: %w", err)
	}
	return buildCostReport(query, aggregate, buckets, groups), nil
}

func validateMetricQuery(tenantID string, period domain.TimeRange, interval string) error {
	if strings.TrimSpace(tenantID) == "" {
		return fmt.Errorf("%w: tenant_id is required", domain.ErrInvalidQuery)
	}
	if period.From.IsZero() || period.To.IsZero() || !period.From.Before(period.To) {
		return fmt.Errorf("%w: invalid time range", domain.ErrInvalidQuery)
	}
	if _, ok := supportedIntervals[interval]; !ok {
		return fmt.Errorf("%w: unsupported interval %q", domain.ErrInvalidQuery, interval)
	}
	return nil
}

func normalizedInterval(value, fallback string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return fallback
	}
	return value
}

func finiteOrZero(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}

func buildCostReport(query domain.CostQuery, aggregate domain.CostAggregate, buckets []domain.CostBucket, groups []domain.CostGroup) domain.CostReport {
	averageMicros := int64(0)
	if aggregate.EventCount > 0 {
		averageMicros = aggregate.TotalMicros / int64(aggregate.EventCount)
	}
	summary := domain.CostSummary{
		TotalCostUSD:           domain.FormatMicrosUSD(aggregate.TotalMicros),
		AverageCostPerEventUSD: domain.FormatMicrosUSD(averageMicros),
		EventCount:             aggregate.EventCount, Currency: "USD", PricingBasis: "provider_reported",
	}
	points := make([]domain.CostPoint, 0, len(buckets))
	cumulative := int64(0)
	for _, bucket := range buckets {
		cumulative += bucket.CostMicros
		points = append(points, domain.CostPoint{
			Timestamp: bucket.Timestamp, CostUSD: domain.FormatMicrosUSD(bucket.CostMicros),
			CumulativeCostUSD: domain.FormatMicrosUSD(cumulative), EventCount: bucket.EventCount,
		})
	}
	breakdown := make([]domain.CostBreakdownItem, 0, len(groups))
	for _, group := range groups {
		percentage := float64(0)
		if aggregate.TotalMicros > 0 {
			percentage = float64(group.CostMicros) * 100 / float64(aggregate.TotalMicros)
		}
		breakdown = append(breakdown, domain.CostBreakdownItem{
			Key: group.Key, CostUSD: domain.FormatMicrosUSD(group.CostMicros),
			EventCount: group.EventCount, Percentage: percentage,
		})
	}
	if points == nil {
		points = []domain.CostPoint{}
	}
	if breakdown == nil {
		breakdown = []domain.CostBreakdownItem{}
	}
	return domain.CostReport{
		From: query.Period.From, To: query.Period.To, Interval: query.Interval,
		SessionID: query.SessionID, GroupBy: query.GroupBy, Summary: summary,
		Points: points, Breakdown: breakdown,
	}
}
