package usecase

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

type ProductUsageService struct {
	consent       domain.ProductConsentRepository
	events        domain.ProductUsageRepository
	salt          string
	retentionDays int
	now           func() time.Time
}

func NewProductUsageService(c domain.ProductConsentRepository, e domain.ProductUsageRepository, salt string, days int) *ProductUsageService {
	return &ProductUsageService{c, e, salt, days, func() time.Time { return time.Now().UTC() }}
}
func (s *ProductUsageService) Consent(ctx context.Context, user string) (domain.ProductConsent, error) {
	return s.consent.Consent(ctx, user)
}
func (s *ProductUsageService) SetConsent(ctx context.Context, user, status, version string) (domain.ProductConsent, error) {
	if version == "" {
		version = domain.ProductUsagePolicyVersion
	}
	if (status != "granted" && status != "denied") || version != domain.ProductUsagePolicyVersion {
		return domain.ProductConsent{}, domain.ErrInvalidProductUsage
	}
	return s.consent.SetConsent(ctx, user, status, version)
}
func (s *ProductUsageService) hash(kind, value string) string {
	mac := hmac.New(sha256.New, []byte(s.salt))
	mac.Write([]byte(kind + "\x00" + value))
	return hex.EncodeToString(mac.Sum(nil))
}
func ValidateProductUsage(batch domain.ProductUsageBatch, now time.Time) error {
	if len(batch.Events) < 1 || len(batch.Events) > 20 {
		return domain.ErrInvalidProductUsage
	}
	for _, e := range batch.Events {
		if !canonicalUUID(e.EventID) || !canonicalUUID(e.SessionID) {
			return domain.ErrInvalidProductUsage
		}
		switch e.RouteKey {
		case "command", "live-studio", "workspace", "ai-host", "products", "stream", "platform", "moderation", "assets", "realtime", "usage", "analytics", "audit":
		default:
			return domain.ErrInvalidProductUsage
		}
		switch e.DeviceClass {
		case "mobile", "tablet", "desktop":
		default:
			return domain.ErrInvalidProductUsage
		}
		switch e.EventType {
		case "session_start", "activity_heartbeat", "screen_view":
			if e.FeatureKey != "" {
				return domain.ErrInvalidProductUsage
			}
		case "feature_use":
			if e.FeatureKey != "project_create" && e.FeatureKey != "live_prepare" {
				return domain.ErrInvalidProductUsage
			}
		default:
			return domain.ErrInvalidProductUsage
		}
		if e.OccurredAt.IsZero() || e.OccurredAt.Before(now.Add(-24*time.Hour)) || e.OccurredAt.After(now.Add(time.Minute)) {
			return domain.ErrInvalidProductUsage
		}
	}
	return nil
}
func canonicalUUID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}
func (s *ProductUsageService) Collect(ctx context.Context, user, tenant string, b domain.ProductUsageBatch) (int, error) {
	now := s.now()
	if len(s.salt) < 32 || s.retentionDays < 1 || s.retentionDays > 365 || !canonicalUUID(user) || !canonicalUUID(tenant) {
		return 0, domain.ErrInvalidProductUsage
	}
	if err := ValidateProductUsage(b, now); err != nil {
		return 0, err
	}
	events := make([]domain.ProductUsageEvent, 0, len(b.Events))
	seen := map[string]domain.ProductUsageInput{}
	for _, e := range b.Events {
		if previous, ok := seen[e.EventID]; ok {
			if previous != e {
				return 0, domain.ErrInvalidProductUsage
			}
			continue
		}
		seen[e.EventID] = e
		events = append(events, domain.ProductUsageEvent{EventID: e.EventID, EventType: e.EventType, TenantID: tenant, UserHash: s.hash("user", user), SessionHash: s.hash("session", user+"/"+tenant+"/"+e.SessionID), RouteKey: e.RouteKey, FeatureKey: e.FeatureKey, DeviceClass: e.DeviceClass, OccurredAt: e.OccurredAt.UTC(), ReceivedAt: now, ExpiresAt: e.OccurredAt.UTC().AddDate(0, 0, s.retentionDays)})
	}
	err := s.consent.WithGranted(ctx, user, func(grantedAt time.Time) error {
		for _, e := range events {
			if e.OccurredAt.Before(grantedAt) {
				return domain.ErrProductConsentRequired
			}
		}
		return s.events.WriteProductUsage(ctx, events)
	})
	if err != nil {
		return 0, err
	}
	return len(events), nil
}
func (s *ProductUsageService) Report(ctx context.Context, p domain.TimeRange, now time.Time) (domain.ProductUsageStats, error) {
	return s.events.ProductUsageReport(ctx, p, now)
}
func (s *ProductUsageService) Coverage(ctx context.Context) domain.ProductConsentCoverage {
	if repo, ok := s.consent.(interface {
		Coverage(context.Context) (domain.ProductConsentCoverage, error)
	}); ok {
		if c, err := repo.Coverage(ctx); err == nil {
			return c
		}
	}
	return domain.ProductConsentCoverage{Availability: "unknown", Reason: "consent_population_source_unavailable", Scope: "current_active_accounts", AsOf: s.now()}
}
