package usecase

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

const maxWebTrafficBatchSize = 20

var (
	webTrafficTargetPattern = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,120}$`)
	webTrafficHostPattern   = regexp.MustCompile(`^[a-z0-9.-]{1,253}$`)
	webTrafficUTMPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,99}$`)
	webTrafficPhonePattern  = regexp.MustCompile(`(?:[0-9][ ._-]?){7,}`)
)

type WebTrafficService struct {
	repository domain.WebTrafficRepository
	tenantID   string
	siteID     string
	visitorKey []byte
	timeout    time.Duration
	now        Clock
}

func NewWebTrafficService(repository domain.WebTrafficRepository, tenantID, siteID, visitorHashSalt string, timeout time.Duration, now Clock) *WebTrafficService {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &WebTrafficService{
		repository: repository,
		tenantID:   strings.TrimSpace(tenantID),
		siteID:     strings.TrimSpace(siteID),
		visitorKey: []byte(visitorHashSalt),
		timeout:    timeout,
		now:        now,
	}
}

func (s *WebTrafficService) Collect(ctx context.Context, visitorToken string, batch domain.WebTrafficBatch) (int, error) {
	if s.repository == nil || s.tenantID == "" || s.siteID == "" || len(s.visitorKey) < 32 {
		return 0, fmt.Errorf("%w: web tracking is not configured", domain.ErrInvalidWebTraffic)
	}
	if strings.TrimSpace(visitorToken) == "" {
		return 0, fmt.Errorf("%w: visitor token is required", domain.ErrInvalidWebTraffic)
	}
	if len(batch.Events) == 0 || len(batch.Events) > maxWebTrafficBatchSize {
		return 0, fmt.Errorf("%w: batch must contain 1-%d events", domain.ErrInvalidWebTraffic, maxWebTrafficBatchSize)
	}

	now := s.now().UTC()
	visitorHash := s.hashVisitor(visitorToken)
	events := make([]domain.WebTrafficEvent, 0, len(batch.Events))
	seen := make(map[string]struct{}, len(batch.Events))
	for index, input := range batch.Events {
		event, err := s.normalizeEvent(input, visitorHash, now, uint64(index))
		if err != nil {
			return 0, err
		}
		if _, duplicate := seen[event.EventID]; duplicate {
			continue
		}
		seen[event.EventID] = struct{}{}
		events = append(events, event)
	}
	if len(events) == 0 {
		return 0, fmt.Errorf("%w: batch contains no unique events", domain.ErrInvalidWebTraffic)
	}
	writeCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	if err := s.repository.WriteWebTrafficEvents(writeCtx, events); err != nil {
		return 0, fmt.Errorf("write web traffic events: %w", err)
	}
	return len(events), nil
}

func (s *WebTrafficService) Report(ctx context.Context, tenantID string, period domain.TimeRange) (domain.WebTrafficReport, error) {
	if s.repository == nil || strings.TrimSpace(tenantID) == "" || s.siteID == "" || period.From.IsZero() || period.To.IsZero() || !period.From.Before(period.To) {
		return domain.WebTrafficReport{}, domain.ErrInvalidQuery
	}
	if period.Bucket == "" {
		period.Bucket = "day"
	}
	switch period.Bucket {
	case "day", "week", "month", "year":
	default:
		return domain.WebTrafficReport{}, domain.ErrInvalidQuery
	}
	queryCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	report, err := s.repository.WebTrafficReport(queryCtx, strings.TrimSpace(tenantID), s.siteID, period)
	if err != nil {
		return domain.WebTrafficReport{}, fmt.Errorf("query web traffic report: %w", err)
	}
	report.From = period.From
	report.To = period.To
	report.SiteID = s.siteID
	report.Source = "first_party_consent"
	report.TimeZone, report.Bucket = "Asia/Ho_Chi_Minh", period.Bucket
	report.Summary.AverageViewsPerSession = finiteMetric(report.Summary.AverageViewsPerSession)
	report.Summary.AverageClicksPerSession = finiteMetric(report.Summary.AverageClicksPerSession)
	report.Summary.AverageSessionsPerVisitor = nil
	if report.Summary.UniqueVisitors > 0 {
		ratio := float64(report.Summary.Sessions) / float64(report.Summary.UniqueVisitors)
		report.Summary.AverageSessionsPerVisitor = &ratio
	}
	report.Summary.EngagementRate = finiteMetric(report.Summary.EngagementRate)
	if report.Points == nil {
		report.Points = []domain.WebTrafficPoint{}
	}
	if report.TopPages == nil {
		report.TopPages = []domain.WebTrafficBreakdownItem{}
	}
	if report.TopTargets == nil {
		report.TopTargets = []domain.WebTrafficBreakdownItem{}
	}
	if report.Frequency == nil {
		report.Frequency = []domain.WebTrafficFrequencyBucket{}
	}
	return report, nil
}

// PlatformWebsiteReport uses only the configured website, never caller tenant/site hints.
func (s *WebTrafficService) PlatformWebsiteReport(ctx context.Context, period domain.TimeRange) (domain.WebTrafficReport, error) {
	return s.Report(ctx, s.tenantID, period)
}

func (s *WebTrafficService) normalizeEvent(input domain.WebTrafficInputEvent, visitorHash string, now time.Time, offset uint64) (domain.WebTrafficEvent, error) {
	eventID := strings.TrimSpace(input.EventID)
	if _, err := uuid.Parse(eventID); err != nil {
		return domain.WebTrafficEvent{}, fmt.Errorf("%w: event_id must be a UUID", domain.ErrInvalidWebTraffic)
	}
	sessionID := strings.TrimSpace(input.SessionID)
	if _, err := uuid.Parse(sessionID); err != nil {
		return domain.WebTrafficEvent{}, fmt.Errorf("%w: session_id must be a UUID", domain.ErrInvalidWebTraffic)
	}
	eventType := strings.ToLower(strings.TrimSpace(input.EventType))
	if eventType != "page_view" && eventType != "click" {
		return domain.WebTrafficEvent{}, fmt.Errorf("%w: unsupported event_type", domain.ErrInvalidWebTraffic)
	}
	path, err := normalizeTrafficPath(input.Path)
	if err != nil {
		return domain.WebTrafficEvent{}, err
	}
	targetKey := strings.TrimSpace(input.TargetKey)
	if eventType == "click" && !webTrafficTargetPattern.MatchString(targetKey) {
		return domain.WebTrafficEvent{}, fmt.Errorf("%w: click target_key is invalid", domain.ErrInvalidWebTraffic)
	}
	if eventType == "page_view" {
		targetKey = ""
	}
	referrerHost := strings.ToLower(strings.TrimSpace(input.ReferrerHost))
	if referrerHost != "" && !webTrafficHostPattern.MatchString(referrerHost) {
		return domain.WebTrafficEvent{}, fmt.Errorf("%w: referrer_host is invalid", domain.ErrInvalidWebTraffic)
	}
	deviceClass := strings.ToLower(strings.TrimSpace(input.DeviceClass))
	if deviceClass != "mobile" && deviceClass != "tablet" && deviceClass != "desktop" {
		return domain.WebTrafficEvent{}, fmt.Errorf("%w: device_class is invalid", domain.ErrInvalidWebTraffic)
	}
	occurredAt := input.OccurredAt.UTC()
	if occurredAt.IsZero() || occurredAt.Before(now.Add(-24*time.Hour)) || occurredAt.After(now.Add(5*time.Minute)) {
		return domain.WebTrafficEvent{}, fmt.Errorf("%w: occurred_at is outside the accepted window", domain.ErrInvalidWebTraffic)
	}
	utmSource, err := normalizeTrafficUTM(input.UTMSource, true)
	if err != nil {
		return domain.WebTrafficEvent{}, err
	}
	utmMedium, err := normalizeTrafficUTM(input.UTMMedium, true)
	if err != nil {
		return domain.WebTrafficEvent{}, err
	}
	utmCampaign, err := normalizeTrafficUTM(input.UTMCampaign, false)
	if err != nil {
		return domain.WebTrafficEvent{}, err
	}
	return domain.WebTrafficEvent{
		TenantID: s.tenantID, SiteID: s.siteID, EventID: eventID, EventType: eventType,
		VisitorIDHash: visitorHash, SessionID: sessionID, Path: path, TargetKey: targetKey,
		ReferrerHost: referrerHost, DeviceClass: deviceClass, OccurredAt: occurredAt,
		UTMSource: utmSource, UTMMedium: utmMedium, UTMCampaign: utmCampaign,
		ReceivedAt: now, IngestionVersion: uint64(now.UnixNano()) + offset,
	}, nil
}

// UTM values are bounded campaign labels, never URLs, contacts, query strings,
// encoded payloads, IP addresses or account links. Never echo rejected values into errors.
func normalizeTrafficUTM(value string, lower bool) (string, error) {
	value = strings.TrimSpace(value)
	if value != "" && (net.ParseIP(value) != nil || !webTrafficUTMPattern.MatchString(value) || webTrafficPhonePattern.MatchString(value)) {
		return "", fmt.Errorf("%w: UTM must be a campaign label of at most 100 ASCII characters", domain.ErrInvalidWebTraffic)
	}
	if lower {
		value = strings.ToLower(value)
	}
	return value, nil
}

func (s *WebTrafficService) hashVisitor(visitorToken string) string {
	mac := hmac.New(sha256.New, s.visitorKey)
	_, _ = mac.Write([]byte("livento:web-traffic:v1:" + s.tenantID + ":" + s.siteID + ":" + visitorToken))
	return hex.EncodeToString(mac.Sum(nil))
}

func normalizeTrafficPath(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 256 || !utf8.ValidString(value) || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") {
		return "", fmt.Errorf("%w: path is invalid", domain.ErrInvalidWebTraffic)
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return "", fmt.Errorf("%w: path contains control characters", domain.ErrInvalidWebTraffic)
		}
	}
	parsed, err := url.ParseRequestURI(value)
	if err != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("%w: path must not contain query or fragment", domain.ErrInvalidWebTraffic)
	}
	return parsed.EscapedPath(), nil
}

func finiteMetric(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	return value
}
