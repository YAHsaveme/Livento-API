package usecase

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

type QueryService struct {
	repository domain.QueryRepository
	timeout    time.Duration
}

func NewQueryService(repository domain.QueryRepository, timeout time.Duration) *QueryService {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return &QueryService{repository: repository, timeout: timeout}
}

func (s *QueryService) Overview(ctx context.Context, tenantID string, period domain.TimeRange) (domain.Overview, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	return s.repository.Overview(ctx, tenantID, period)
}

func (s *QueryService) TimeSeries(ctx context.Context, tenantID, metric, interval string, period domain.TimeRange) ([]domain.TimeSeriesPoint, error) {
	metric = strings.ToLower(strings.TrimSpace(metric))
	interval = strings.ToLower(strings.TrimSpace(interval))
	if metric == "" {
		metric = "engagements"
	}
	if interval == "" {
		interval = "day"
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	points, err := s.repository.TimeSeries(ctx, tenantID, metric, interval, period)
	if err != nil {
		return nil, fmt.Errorf("query %s time series: %w", metric, err)
	}
	return points, nil
}

func (s *QueryService) UsageBreakdown(ctx context.Context, tenantID string, period domain.TimeRange) ([]domain.BreakdownItem, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	return s.repository.UsageBreakdown(ctx, tenantID, period)
}

func (s *QueryService) PlatformBreakdown(ctx context.Context, tenantID string, period domain.TimeRange) ([]domain.BreakdownItem, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	return s.repository.PlatformBreakdown(ctx, tenantID, period)
}

func (s *QueryService) StreamSummary(ctx context.Context, tenantID, sessionID string) (domain.StreamSummary, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	return s.repository.StreamSummary(ctx, tenantID, sessionID)
}
