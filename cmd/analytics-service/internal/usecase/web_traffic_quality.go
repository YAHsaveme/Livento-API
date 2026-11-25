package usecase

import (
	"context"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func (s *WebTrafficService) PlatformWebsiteQuality(ctx context.Context, period domain.TimeRange) (domain.WebTrafficQuality, error) {
	if s.repository == nil || s.tenantID == "" || s.siteID == "" || period.From.IsZero() || !period.From.Before(period.To) {
		return domain.WebTrafficQuality{}, domain.ErrInvalidQuery
	}
	queryCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	return s.repository.WebTrafficQuality(queryCtx, s.tenantID, s.siteID, period)
}
