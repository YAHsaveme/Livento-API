package usecase

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

const maxBroadcastDestinationsPerResolve = 8

type BroadcastDestinationOptions struct {
	AllowedHostSuffixes []string
	StrictHostAllowlist bool
}

type BroadcastDestinationService struct {
	repository domain.BroadcastDestinationRepository
	options    BroadcastDestinationOptions
}

func NewBroadcastDestinationService(
	repository domain.BroadcastDestinationRepository,
	options BroadcastDestinationOptions,
) *BroadcastDestinationService {
	options.AllowedHostSuffixes = normalizeHostSuffixes(options.AllowedHostSuffixes)
	return &BroadcastDestinationService{repository: repository, options: options}
}

func (s *BroadcastDestinationService) Create(
	ctx context.Context,
	tenantID,
	actorID string,
	req domain.CreateBroadcastDestinationRequest,
) (*domain.BroadcastDestination, error) {
	tenantID = strings.TrimSpace(tenantID)
	actorID = strings.TrimSpace(actorID)
	platform := normalizeCatalogPlatform(req.Platform)
	name := strings.TrimSpace(req.Name)
	if tenantID == "" || actorID == "" || name == "" {
		return nil, fmt.Errorf("%w: tenant, actor and destination name are required", domain.ErrValidation)
	}
	if len(name) > 120 {
		return nil, fmt.Errorf("%w: destination name is too long", domain.ErrValidation)
	}
	if !isSupportedBroadcastPlatform(platform) {
		return nil, fmt.Errorf("%w: %s", domain.ErrUnsupportedPlatform, platform)
	}

	plaintextURL, err := buildBroadcastURL(req)
	if err != nil {
		return nil, err
	}
	parsed, err := validateBroadcastURL(plaintextURL)
	if err != nil {
		return nil, err
	}
	if !s.hostAllowed(parsed.Hostname()) {
		return nil, fmt.Errorf("%w: %s", domain.ErrBroadcastDestinationHostDenied, parsed.Hostname())
	}

	destination := domain.BroadcastDestination{
		ID:          uuid.NewString(),
		TenantID:    tenantID,
		Platform:    platform,
		Name:        name,
		Status:      "active",
		RedactedURL: redactBroadcastURL(parsed),
		CreatedBy:   actorID,
	}
	return s.repository.CreateBroadcastDestination(ctx, destination, plaintextURL)
}

func (s *BroadcastDestinationService) List(
	ctx context.Context,
	tenantID,
	platform string,
) ([]domain.BroadcastDestination, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	if platform = strings.TrimSpace(platform); platform != "" {
		platform = normalizeCatalogPlatform(platform)
		if !isSupportedBroadcastPlatform(platform) {
			return nil, fmt.Errorf("%w: %s", domain.ErrUnsupportedPlatform, platform)
		}
	}
	return s.repository.ListBroadcastDestinations(ctx, tenantID, platform)
}

func (s *BroadcastDestinationService) Disable(ctx context.Context, tenantID, destinationID string) error {
	tenantID = strings.TrimSpace(tenantID)
	destinationID = strings.TrimSpace(destinationID)
	if tenantID == "" || uuid.Validate(destinationID) != nil {
		return fmt.Errorf("%w: valid tenant and destination id are required", domain.ErrValidation)
	}
	return s.repository.DisableBroadcastDestination(ctx, tenantID, destinationID)
}

func (s *BroadcastDestinationService) Resolve(
	ctx context.Context,
	req domain.ResolveBroadcastDestinationsRequest,
) ([]domain.ResolvedBroadcastDestination, error) {
	req.TenantID = strings.TrimSpace(req.TenantID)
	if req.TenantID == "" || len(req.DestinationIDs) == 0 {
		return nil, fmt.Errorf("%w: tenant_id and destination_ids are required", domain.ErrValidation)
	}
	if len(req.DestinationIDs) > maxBroadcastDestinationsPerResolve {
		return nil, fmt.Errorf("%w: at most %d destinations are allowed", domain.ErrValidation, maxBroadcastDestinationsPerResolve)
	}
	seen := make(map[string]struct{}, len(req.DestinationIDs))
	ids := make([]string, 0, len(req.DestinationIDs))
	for _, rawID := range req.DestinationIDs {
		id := strings.TrimSpace(rawID)
		if uuid.Validate(id) != nil {
			return nil, fmt.Errorf("%w: invalid destination id", domain.ErrValidation)
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return s.repository.ResolveBroadcastDestinations(ctx, req.TenantID, ids)
}

func buildBroadcastURL(req domain.CreateBroadcastDestinationRequest) (string, error) {
	if direct := strings.TrimSpace(req.RTMPURL); direct != "" {
		if strings.TrimSpace(req.StreamURL) != "" || strings.TrimSpace(req.StreamKey) != "" {
			return "", fmt.Errorf("%w: provide rtmp_url or stream_url + stream_key, not both", domain.ErrValidation)
		}
		return direct, nil
	}
	streamURL := strings.TrimSpace(req.StreamURL)
	streamKey := strings.TrimSpace(req.StreamKey)
	if streamURL == "" || streamKey == "" {
		return "", fmt.Errorf("%w: stream_url and stream_key are required", domain.ErrValidation)
	}
	if strings.ContainsAny(streamKey, "\r\n\t") {
		return "", fmt.Errorf("%w: stream_key contains invalid characters", domain.ErrValidation)
	}
	return strings.TrimRight(streamURL, "/") + "/" + strings.TrimLeft(streamKey, "/"), nil
}

func validateBroadcastURL(raw string) (*url.URL, error) {
	if len(raw) > 4096 {
		return nil, fmt.Errorf("%w: broadcast URL is too long", domain.ErrValidation)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid broadcast URL", domain.ErrValidation)
	}
	if parsed.Scheme != "rtmp" && parsed.Scheme != "rtmps" {
		return nil, fmt.Errorf("%w: only rtmp and rtmps are accepted", domain.ErrValidation)
	}
	if parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, fmt.Errorf("%w: invalid broadcast URL authority", domain.ErrValidation)
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return nil, domain.ErrBroadcastDestinationHostDenied
	}
	if ip := net.ParseIP(host); ip != nil {
		return nil, domain.ErrBroadcastDestinationHostDenied
	}
	return parsed, nil
}

func (s *BroadcastDestinationService) hostAllowed(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if len(s.options.AllowedHostSuffixes) == 0 {
		return !s.options.StrictHostAllowlist
	}
	for _, suffix := range s.options.AllowedHostSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

func redactBroadcastURL(parsed *url.URL) string {
	if parsed == nil {
		return "[redacted]"
	}
	return parsed.Scheme + "://" + parsed.Host + "/…"
}

func normalizeHostSuffixes(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		value := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
		if value == "" || net.ParseIP(value) != nil {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func isSupportedBroadcastPlatform(platform string) bool {
	switch platform {
	case domain.PlatformTikTok,
		domain.PlatformFacebook,
		domain.PlatformYouTube,
		domain.PlatformInstagram,
		domain.PlatformTwitch,
		domain.PlatformShopee,
		domain.PlatformLazada,
		domain.PlatformZalo,
		domain.PlatformX,
		domain.PlatformLinkedIn,
		domain.PlatformKick,
		domain.PlatformCustom:
		return true
	default:
		return false
	}
}

func ParseBroadcastHostAllowlist(raw string) []string {
	return normalizeHostSuffixes(strings.Split(raw, ","))
}
