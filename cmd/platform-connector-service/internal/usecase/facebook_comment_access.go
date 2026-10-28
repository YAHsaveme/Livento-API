package usecase

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
)

const defaultFacebookCommentRequiredPermission = "pages_read_user_content"

// FacebookDevelopmentAsset is trusted server configuration. It binds one
// development Page connection to the configured Meta app/environment.
type FacebookDevelopmentAsset struct {
	TenantID     string `json:"tenant_id"`
	ConnectionID string `json:"connection_id"`
	PageID       string `json:"page_id"`
	AppID        string `json:"app_id"`
	Environment  string `json:"environment"`
}

type FacebookCommentAccessPolicyConfig struct {
	Mode                 string
	AppID                string
	Environment          string
	ProductionApproved   bool
	RequiredPermissions  []string
	DevelopmentAllowlist []FacebookDevelopmentAsset
	ConfigurationError   string
}

// FacebookCommentAccessPolicy decides access solely from server configuration
// and a stored connection. There is intentionally no request-provided mode or
// asset input in this API.
type FacebookCommentAccessPolicy struct {
	mode                 string
	appID                string
	environment          string
	productionApproved   bool
	requiredPermissions  []string
	developmentAllowlist []FacebookDevelopmentAsset
	configurationError   string
	// appRoles: DEVELOPMENT_APP_ROLES. No per-asset allowlist: with Standard access only people holding a role
	// on the Meta app can grant the Page permissions, and the operator decides who gets a role.
	appRoles bool
}

func LoadFacebookCommentAccessPolicy() FacebookCommentAccessPolicy {
	allowlist, err := parseFacebookDevelopmentAllowlist(config.GetEnv("FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST", ""))
	configurationError := ""
	if err != nil {
		configurationError = err.Error()
	}
	requiredPermissions, err := parseFacebookPermissionList(config.GetEnv("FACEBOOK_COMMENT_REQUIRED_PERMISSIONS", defaultFacebookCommentRequiredPermission))
	if err != nil {
		configurationError = firstFacebookConfigurationError(configurationError, err.Error())
	}
	return NewFacebookCommentAccessPolicy(FacebookCommentAccessPolicyConfig{
		Mode:                 config.GetEnv("FACEBOOK_COMMENT_ACCESS_MODE", "production"),
		AppID:                config.GetEnv("FACEBOOK_APP_ID", ""),
		Environment:          config.GetEnv("APP_ENV", "development"),
		ProductionApproved:   config.GetEnvBool("FACEBOOK_COMMENT_APP_REVIEW_APPROVED", false),
		RequiredPermissions:  requiredPermissions,
		DevelopmentAllowlist: allowlist,
		ConfigurationError:   configurationError,
	})
}

func NewFacebookCommentAccessPolicy(cfg FacebookCommentAccessPolicyConfig) FacebookCommentAccessPolicy {
	requiredPermissions, requiredPermissionsErr := normalizeFacebookPermissions(cfg.RequiredPermissions)
	policy := FacebookCommentAccessPolicy{
		appID:                strings.TrimSpace(cfg.AppID),
		environment:          strings.ToLower(strings.TrimSpace(cfg.Environment)),
		productionApproved:   cfg.ProductionApproved,
		requiredPermissions:  requiredPermissions,
		developmentAllowlist: append([]FacebookDevelopmentAsset(nil), cfg.DevelopmentAllowlist...),
		configurationError:   strings.TrimSpace(cfg.ConfigurationError),
	}
	if requiredPermissionsErr != nil {
		policy.configurationError = firstFacebookConfigurationError(policy.configurationError, requiredPermissionsErr.Error())
	}
	if policy.environment == "" {
		policy.environment = "development"
	}
	switch strings.ToUpper(strings.TrimSpace(cfg.Mode)) {
	case "", "PRODUCTION":
		policy.mode = domain.FacebookCommentAccessModeProduction
	case "DEVELOPMENT_TEST", "DEVELOPMENT", "TEST":
		policy.mode = domain.FacebookCommentAccessModeDevelopmentTest
	case "DEVELOPMENT_APP_ROLES":
		policy.mode = domain.FacebookCommentAccessModeDevelopmentTest
		policy.appRoles = true
	default:
		policy.mode = domain.FacebookCommentAccessModeProduction
		policy.configurationError = firstFacebookConfigurationError(policy.configurationError, "FACEBOOK_COMMENT_ACCESS_MODE must be DEVELOPMENT_TEST, DEVELOPMENT_APP_ROLES or PRODUCTION")
	}
	if len(policy.requiredPermissions) == 0 {
		policy.configurationError = firstFacebookConfigurationError(policy.configurationError, "FACEBOOK_COMMENT_REQUIRED_PERMISSIONS must contain at least one permission")
	}
	if policy.mode == domain.FacebookCommentAccessModeDevelopmentTest {
		if policy.appID == "" {
			policy.configurationError = firstFacebookConfigurationError(policy.configurationError, "FACEBOOK_APP_ID is required for development/test comment access")
		}
		if len(policy.developmentAllowlist) == 0 && !policy.appRoles {
			policy.configurationError = firstFacebookConfigurationError(policy.configurationError, "FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST must contain a permitted development asset")
		}
		if err := validateFacebookDevelopmentAllowlist(policy.developmentAllowlist); err != nil {
			policy.configurationError = firstFacebookConfigurationError(policy.configurationError, err.Error())
		}
	}
	return policy
}

func (p FacebookCommentAccessPolicy) ConfigurationError() error {
	if p.configurationError == "" {
		return nil
	}
	return fmt.Errorf("Facebook comment access configuration: %s", p.configurationError)
}

func (p FacebookCommentAccessPolicy) Evaluate(connection *domain.PlatformConnection, now time.Time) *domain.FacebookCommentAccess {
	access := &domain.FacebookCommentAccess{
		Mode:                      p.mode,
		ProductionApprovalPresent: p.productionApproved,
		RequiredPermissions:       append([]string(nil), p.requiredPermissions...),
	}
	if p.configurationError != "" {
		if p.mode == domain.FacebookCommentAccessModeDevelopmentTest {
			access.BlockedReason = "development_configuration_invalid"
		} else {
			access.BlockedReason = "configuration_invalid"
		}
		return access
	}
	if connection == nil || strings.TrimSpace(connection.ID) == "" {
		access.BlockedReason = "connection_not_found"
		return access
	}
	if connection.Platform != domain.PlatformFacebook {
		access.BlockedReason = "facebook_connection_required"
		return access
	}
	if connection.Status != domain.ConnectionStatusActive {
		access.BlockedReason = "connection_not_active"
		return access
	}
	if connection.TokenExpiresAt != nil && !connection.TokenExpiresAt.After(now.UTC()) {
		access.BlockedReason = "token_expired"
		return access
	}
	permissions, ok := facebookGrantedPermissionEvidence(connection.Metadata)
	if !ok {
		access.BlockedReason = "permission_evidence_unavailable"
		return access
	}
	for _, permission := range p.requiredPermissions {
		if !permissions[permission] {
			access.MissingPermissions = append(access.MissingPermissions, permission)
		}
	}
	if len(access.MissingPermissions) > 0 {
		access.BlockedReason = "required_permissions_missing"
		return access
	}

	if p.mode == domain.FacebookCommentAccessModeProduction {
		if !p.productionApproved {
			access.BlockedReason = "production_approval_absent"
			return access
		}
		access.Allowed = true
		return access
	}

	if !p.developmentAssetPermitted(connection) {
		access.BlockedReason = "development_asset_not_permitted"
		return access
	}
	access.DevelopmentEligible = true
	access.Allowed = true
	return access
}

func (p FacebookCommentAccessPolicy) developmentAssetPermitted(connection *domain.PlatformConnection) bool {
	if p.appRoles {
		return true
	}
	for _, asset := range p.developmentAllowlist {
		if asset.TenantID == strings.TrimSpace(connection.TenantID) &&
			asset.ConnectionID == strings.TrimSpace(connection.ID) &&
			asset.PageID == strings.TrimSpace(connection.ExternalAccountID) &&
			asset.AppID == p.appID &&
			strings.EqualFold(asset.Environment, p.environment) {
			return true
		}
	}
	return false
}

func facebookGrantedPermissionEvidence(metadata map[string]any) (map[string]bool, bool) {
	if metadata == nil {
		return nil, false
	}
	raw, ok := metadata["facebook_authorization"].(map[string]any)
	if !ok || raw == nil || raw["source"] != "graph_user_permissions" {
		return nil, false
	}
	checkedAt, ok := raw["checked_at"].(string)
	if !ok || checkedAt == "" {
		return nil, false
	}
	if _, err := time.Parse(time.RFC3339, checkedAt); err != nil {
		return nil, false
	}
	rawPermissions, ok := raw["permissions"].(map[string]any)
	if !ok || len(rawPermissions) == 0 {
		return nil, false
	}
	permissions := make(map[string]bool, len(rawPermissions))
	for name, rawStatus := range rawPermissions {
		status, ok := rawStatus.(string)
		if !ok || !isFacebookPermissionName(name) || (status != "granted" && status != "declined" && status != "expired") {
			return nil, false
		}
		permissions[name] = status == "granted"
	}
	return permissions, true
}

func parseFacebookDevelopmentAllowlist(raw string) ([]FacebookDevelopmentAsset, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewBufferString(raw))
	decoder.DisallowUnknownFields()
	var assets []FacebookDevelopmentAsset
	if err := decoder.Decode(&assets); err != nil {
		return nil, fmt.Errorf("FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST must be a JSON array: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST must contain one JSON value")
	}
	if err := validateFacebookDevelopmentAllowlist(assets); err != nil {
		return nil, err
	}
	return assets, nil
}

func validateFacebookDevelopmentAllowlist(assets []FacebookDevelopmentAsset) error {
	seen := map[string]struct{}{}
	for index := range assets {
		asset := &assets[index]
		asset.TenantID = strings.TrimSpace(asset.TenantID)
		asset.ConnectionID = strings.TrimSpace(asset.ConnectionID)
		asset.PageID = strings.TrimSpace(asset.PageID)
		asset.AppID = strings.TrimSpace(asset.AppID)
		asset.Environment = strings.ToLower(strings.TrimSpace(asset.Environment))
		if asset.TenantID == "" || asset.ConnectionID == "" || asset.PageID == "" || asset.AppID == "" || asset.Environment == "" {
			return fmt.Errorf("FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST asset %d requires tenant_id, connection_id, page_id, app_id and environment", index)
		}
		key := strings.Join([]string{asset.TenantID, asset.ConnectionID, asset.PageID, asset.AppID, asset.Environment}, "\x00")
		if _, exists := seen[key]; exists {
			return fmt.Errorf("FACEBOOK_COMMENT_DEVELOPMENT_TEST_ALLOWLIST contains a duplicate asset")
		}
		seen[key] = struct{}{}
	}
	return nil
}

func parseFacebookPermissionList(raw string) ([]string, error) {
	return normalizeFacebookPermissions(strings.Split(raw, ","))
}

func normalizeFacebookPermissions(values []string) ([]string, error) {
	seen := map[string]struct{}{}
	permissions := make([]string, 0, len(values))
	for index, value := range values {
		permission := strings.ToLower(strings.TrimSpace(value))
		if !isFacebookPermissionName(permission) {
			return nil, fmt.Errorf("FACEBOOK_COMMENT_REQUIRED_PERMISSIONS token %d is invalid", index+1)
		}
		if _, exists := seen[permission]; exists {
			continue
		}
		seen[permission] = struct{}{}
		permissions = append(permissions, permission)
	}
	sort.Strings(permissions)
	return permissions, nil
}

func isFacebookPermissionName(value string) bool {
	if value == "" {
		return false
	}
	for index, char := range value {
		isLowerLetter := char >= 'a' && char <= 'z'
		isDigit := char >= '0' && char <= '9'
		if !isLowerLetter && !isDigit && char != '_' {
			return false
		}
		if index == 0 && !isLowerLetter {
			return false
		}
	}
	return true
}

func firstFacebookConfigurationError(existing, next string) string {
	if existing != "" {
		return existing
	}
	return next
}
