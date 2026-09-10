package usecase

import (
	"context"
	"fmt"
	"strings"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type PlatformIntegrationService struct {
	repository  platformConnectionLister
	definitions []domain.PlatformDefinition
	runtime     map[string]PlatformRuntimeConfig
	clock       Clock
}

type platformConnectionLister interface {
	ListConnections(ctx context.Context, tenantID, platform string) ([]*domain.PlatformConnection, error)
}

func NewPlatformIntegrationService(repository platformConnectionLister, runtime map[string]PlatformRuntimeConfig, clock Clock) *PlatformIntegrationService {
	if clock == nil {
		clock = realClock{}
	}
	if runtime == nil {
		runtime = map[string]PlatformRuntimeConfig{}
	}
	return &PlatformIntegrationService{
		repository:  repository,
		definitions: defaultPlatformDefinitions(),
		runtime:     runtime,
		clock:       clock,
	}
}

func (s *PlatformIntegrationService) Catalog(ctx context.Context, tenantID string) (*domain.PlatformIntegrationCatalog, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	connections, err := s.repository.ListConnections(ctx, tenantID, "")
	if err != nil {
		return nil, fmt.Errorf("list platform connections: %w", err)
	}

	items := make([]domain.PlatformIntegrationStatus, 0, len(s.definitions))
	for _, definition := range s.definitions {
		items = append(items, s.buildStatus(definition, connections))
	}
	return &domain.PlatformIntegrationCatalog{
		TenantID:    tenantID,
		GeneratedAt: s.clock.Now().UTC(),
		Items:       items,
	}, nil
}

func (s *PlatformIntegrationService) Readiness(ctx context.Context, tenantID, platform string) (*domain.PlatformIntegrationStatus, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	platform = normalizeCatalogPlatform(platform)
	definition, ok := s.definition(platform)
	if !ok {
		return nil, fmt.Errorf("%w: %s", domain.ErrUnsupportedPlatform, platform)
	}
	connections, err := s.repository.ListConnections(ctx, tenantID, platform)
	if err != nil {
		return nil, fmt.Errorf("list %s connections: %w", platform, err)
	}
	status := s.buildStatus(definition, connections)
	return &status, nil
}

func (s *PlatformIntegrationService) buildStatus(definition domain.PlatformDefinition, connections []*domain.PlatformConnection) domain.PlatformIntegrationStatus {
	runtime := s.runtime[definition.ID]
	active := 0
	count := 0
	for _, connection := range connections {
		if connection == nil || connection.Platform != definition.ID {
			continue
		}
		count++
		if connection.Status == domain.ConnectionStatusActive {
			active++
		}
	}

	state, actions := integrationState(definition, runtime, active)
	return domain.PlatformIntegrationStatus{
		Platform:              definition,
		State:                 state,
		Configured:            runtime.CredentialsConfigured || runtime.RTMPEnabled || active > 0,
		PartnerApproved:       runtime.PartnerApproved,
		RTMPEnabled:           runtime.RTMPEnabled,
		WebhookConfigured:     runtime.WebhookConfigured,
		ConnectionCount:       count,
		ActiveConnectionCount: active,
		MissingConfiguration:  append([]string(nil), runtime.MissingConfiguration...),
		RequiredActions:       actions,
		OAuthAdapterAvailable: oauthAdapterAvailable(definition.ID),
		LiveControlAvailable:  liveControlAdapterAvailable(definition.ID) && runtime.RTMPEnabled && runtime.PartnerApproved,
	}
}

func (s *PlatformIntegrationService) definition(platform string) (domain.PlatformDefinition, bool) {
	for _, definition := range s.definitions {
		if definition.ID == platform {
			return definition, true
		}
	}
	return domain.PlatformDefinition{}, false
}

func integrationState(definition domain.PlatformDefinition, runtime PlatformRuntimeConfig, active int) (string, []string) {
	if (definition.AccessLevel == domain.PlatformAccessPartnerApproval || definition.AccessLevel == domain.PlatformAccessAppReview) && !runtime.PartnerApproved {
		return domain.IntegrationStateRequiresPartnerApproval, []string{
			"Đội LIVENTO cần hoàn tất xét duyệt với nền tảng trước khi bật kênh cho phiên thật.",
		}
	}
	if active > 0 {
		return domain.IntegrationStateConnected, nil
	}
	if definition.AccessLevel == domain.PlatformAccessManualRTMP || definition.AccessLevel == domain.PlatformAccessCustom {
		return domain.IntegrationStateManualSetup, []string{
			"Liên hệ đội LIVENTO để thiết lập thông tin phát sóng an toàn cho kênh này.",
		}
	}
	if definition.Capabilities.OAuth && !runtime.CredentialsConfigured {
		return domain.IntegrationStateMissingCredentials, []string{
			"Đội LIVENTO cần hoàn tất cấu hình ứng dụng trước khi doanh nghiệp có thể kết nối.",
		}
	}
	if definition.Capabilities.OAuth && !oauthAdapterAvailable(definition.ID) {
		return domain.IntegrationStateImplementationPending, []string{
			"Kênh đang được chuẩn bị và chưa thể bật cho phiên phát thật.",
		}
	}
	return domain.IntegrationStateReadyToConnect, []string{
		"Kết nối tài khoản của doanh nghiệp để đưa kênh này vào Studio.",
	}
}

func oauthAdapterAvailable(platform string) bool {
	switch platform {
	case domain.PlatformTikTok, domain.PlatformTikTokShop, domain.PlatformYouTube, domain.PlatformFacebook, domain.PlatformTwitch:
		return true
	default:
		return false
	}
}

func liveControlAdapterAvailable(platform string) bool {
	// TikTok has an explicitly approved/manual RTMP path. The public TikTok
	// developer product does not expose a general create-LIVE API.
	return platform == domain.PlatformTikTok
}

func normalizeCatalogPlatform(value string) string {
	normalized := strings.ToLower(strings.TrimSpace(value))
	normalized = strings.ReplaceAll(normalized, "-", "_")
	switch normalized {
	case "fb", "meta", "facebook_live":
		return domain.PlatformFacebook
	case "ig", "instagram_live":
		return domain.PlatformInstagram
	case "yt", "youtube_live":
		return domain.PlatformYouTube
	case "twitter":
		return domain.PlatformX
	case "shopee_live":
		return domain.PlatformShopee
	case "tiktokshop", "tik_tok_shop", "tt_shop":
		return domain.PlatformTikTokShop
	case "lazlive", "lazada_live":
		return domain.PlatformLazada
	case "zalo_oa":
		return domain.PlatformZalo
	default:
		return normalized
	}
}
