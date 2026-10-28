package usecase

import (
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
)

const defaultFacebookLiveRequiredPermissions = "pages_read_engagement,pages_manage_posts,publish_video"

// FacebookLiveAccessPolicy intentionally reuses the P0-FB-008 trusted-asset
// shape while requiring its own live permission and approval evidence. Comment
// access never implies Live lifecycle permission.
type FacebookLiveAccessPolicy struct {
	mode                 string
	appID                string
	environment          string
	productionApproved   bool
	requiredPermissions  []string
	developmentAllowlist []FacebookDevelopmentAsset
	configurationError   string
	appRoles             bool // DEVELOPMENT_APP_ROLES: no allowlist, Meta app roles gate who can connect a Page
}

type FacebookLiveAccessPolicyConfig struct {
	Mode                 string
	AppID                string
	Environment          string
	ProductionApproved   bool
	RequiredPermissions  []string
	DevelopmentAllowlist []FacebookDevelopmentAsset
	ConfigurationError   string
}

func LoadFacebookLiveAccessPolicy() FacebookLiveAccessPolicy {
	allowlist, allowlistErr := parseFacebookDevelopmentAllowlist(config.GetEnv("FACEBOOK_LIVE_DEVELOPMENT_TEST_ALLOWLIST", ""))
	permissions, permissionsErr := parseFacebookPermissionList(config.GetEnv("FACEBOOK_LIVE_REQUIRED_PERMISSIONS", defaultFacebookLiveRequiredPermissions))
	configurationError := ""
	if allowlistErr != nil {
		configurationError = allowlistErr.Error()
	}
	if permissionsErr != nil {
		configurationError = firstFacebookConfigurationError(configurationError, permissionsErr.Error())
	}
	return NewFacebookLiveAccessPolicy(FacebookLiveAccessPolicyConfig{
		Mode:                 config.GetEnv("FACEBOOK_LIVE_ACCESS_MODE", "production"),
		AppID:                config.GetEnv("FACEBOOK_APP_ID", ""),
		Environment:          config.GetEnv("APP_ENV", "development"),
		ProductionApproved:   config.GetEnvBool("FACEBOOK_LIVE_APP_REVIEW_APPROVED", false),
		RequiredPermissions:  permissions,
		DevelopmentAllowlist: allowlist,
		ConfigurationError:   configurationError,
	})
}

func NewFacebookLiveAccessPolicy(cfg FacebookLiveAccessPolicyConfig) FacebookLiveAccessPolicy {
	required, requiredErr := normalizeFacebookPermissions(cfg.RequiredPermissions)
	p := FacebookLiveAccessPolicy{
		appID: strings.TrimSpace(cfg.AppID), environment: strings.ToLower(strings.TrimSpace(cfg.Environment)),
		productionApproved: cfg.ProductionApproved, requiredPermissions: required,
		developmentAllowlist: append([]FacebookDevelopmentAsset(nil), cfg.DevelopmentAllowlist...),
		configurationError:   strings.TrimSpace(cfg.ConfigurationError),
	}
	if requiredErr != nil {
		p.configurationError = firstFacebookConfigurationError(p.configurationError, requiredErr.Error())
	}
	if p.environment == "" {
		p.environment = "development"
	}
	switch strings.ToUpper(strings.TrimSpace(cfg.Mode)) {
	case "", "PRODUCTION":
		p.mode = domain.FacebookCommentAccessModeProduction
	case "DEVELOPMENT_TEST", "DEVELOPMENT", "TEST":
		p.mode = domain.FacebookCommentAccessModeDevelopmentTest
	case "DEVELOPMENT_APP_ROLES":
		p.mode = domain.FacebookCommentAccessModeDevelopmentTest
		p.appRoles = true
	default:
		p.mode = domain.FacebookCommentAccessModeProduction
		p.configurationError = firstFacebookConfigurationError(p.configurationError, "FACEBOOK_LIVE_ACCESS_MODE must be DEVELOPMENT_TEST, DEVELOPMENT_APP_ROLES or PRODUCTION")
	}
	if len(p.requiredPermissions) == 0 {
		p.configurationError = firstFacebookConfigurationError(p.configurationError, "FACEBOOK_LIVE_REQUIRED_PERMISSIONS must contain at least one permission")
	}
	if p.mode == domain.FacebookCommentAccessModeDevelopmentTest {
		if p.appID == "" {
			p.configurationError = firstFacebookConfigurationError(p.configurationError, "FACEBOOK_APP_ID is required for development/test live access")
		}
		if len(p.developmentAllowlist) == 0 && !p.appRoles {
			p.configurationError = firstFacebookConfigurationError(p.configurationError, "FACEBOOK_LIVE_DEVELOPMENT_TEST_ALLOWLIST must contain a permitted development asset")
		}
		if err := validateFacebookDevelopmentAllowlist(p.developmentAllowlist); err != nil {
			p.configurationError = firstFacebookConfigurationError(p.configurationError, err.Error())
		}
	}
	return p
}

func (p FacebookLiveAccessPolicy) Evaluate(connection *domain.PlatformConnection, now time.Time) error {
	if p.configurationError != "" {
		return fmt.Errorf("%w: live access configuration invalid", domain.ErrFacebookLiveAccessDenied)
	}
	if connection == nil || strings.TrimSpace(connection.ID) == "" || connection.Platform != domain.PlatformFacebook || connection.Status != domain.ConnectionStatusActive {
		return domain.ErrFacebookLiveAccessDenied
	}
	if connection.TokenExpiresAt != nil && !connection.TokenExpiresAt.After(now.UTC()) {
		return domain.ErrFacebookLiveAccessDenied
	}
	permissions, ok := facebookGrantedPermissionEvidence(connection.Metadata)
	if !ok {
		return domain.ErrFacebookLiveAccessDenied
	}
	for _, permission := range p.requiredPermissions {
		if !permissions[permission] {
			return domain.ErrFacebookLiveAccessDenied
		}
	}
	if p.mode == domain.FacebookCommentAccessModeProduction {
		if !p.productionApproved {
			return domain.ErrFacebookLiveAccessDenied
		}
		return nil
	}
	if p.appRoles {
		return nil
	}
	for _, asset := range p.developmentAllowlist {
		if asset.TenantID == strings.TrimSpace(connection.TenantID) && asset.ConnectionID == strings.TrimSpace(connection.ID) && asset.PageID == strings.TrimSpace(connection.ExternalAccountID) && asset.AppID == p.appID && strings.EqualFold(asset.Environment, p.environment) {
			return nil
		}
	}
	return domain.ErrFacebookLiveAccessDenied
}
