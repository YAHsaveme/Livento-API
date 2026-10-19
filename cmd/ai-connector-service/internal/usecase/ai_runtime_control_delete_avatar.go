package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"strings"
	"unicode/utf8"
)

func (u *aiRuntimeAvatarUsecase) DeleteAvatar(ctx context.Context, tenantID, avatarID string) error {
	avatar, err := u.repo.GetRuntimeAvatar(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(avatarID))
	if err != nil {
		return err
	}
	if err := u.provider.DeleteAvatar(ctx, avatar.RuntimeAvatarID); err != nil && !isRuntimeNotFound(err) {
		return err
	}
	return u.repo.DeleteRuntimeAvatar(ctx, avatar.TenantID, avatar.ID, u.clock())
}

func (u *aiRuntimeAvatarUsecase) RegenerateIdle(ctx context.Context, tenantID, avatarID string) (map[string]any, error) {
	avatar, err := u.repo.GetRuntimeAvatar(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(avatarID))
	if err != nil {
		return nil, err
	}
	return u.provider.RegenerateAvatarIdle(ctx, avatar.RuntimeAvatarID)
}

func hashRuntimeStartRequest(streamSessionID string, isSandbox bool, members []runtimeMemberStartSpec) (string, error) {
	type hashMember struct {
		AIHostID       string  `json:"ai_host_id"`
		AIHostConfigID string  `json:"ai_host_config_id"`
		AvatarID       string  `json:"avatar_id,omitempty"`
		CatalogID      string  `json:"avatar_catalog_id,omitempty"`
		ProviderRef    string  `json:"avatar_catalog_provider_ref,omitempty"`
		VoiceID        string  `json:"avatar_catalog_voice_id,omitempty"`
		TTSTempo       float64 `json:"avatar_catalog_tts_tempo,omitempty"`
		Role           string  `json:"role"`
		Position       int     `json:"position"`
	}
	cast := make([]hashMember, 0, len(members))
	for _, member := range members {
		avatarID := ""
		if member.Avatar != nil {
			avatarID = member.Avatar.ID
		}
		catalogID, providerRef, voiceID := "", "", ""
		ttsTempo := float64(0)
		if member.AvatarCatalog != nil {
			catalogID = member.AvatarCatalog.ID
			providerRef = member.AvatarCatalog.ProviderRef
			voiceID = member.AvatarCatalog.VoiceID
			ttsTempo = member.AvatarCatalog.TTSTempo
		}
		cast = append(cast, hashMember{
			AIHostID: member.Cast.AIHostID, AIHostConfigID: member.Cast.AIHostConfigID,
			AvatarID: avatarID, CatalogID: catalogID, ProviderRef: providerRef, VoiceID: voiceID, TTSTempo: ttsTempo,
			Role: member.Cast.Role, Position: member.Cast.Position,
		})
	}
	payload, err := json.Marshal(struct {
		StreamSessionID string       `json:"stream_session_id"`
		IsSandbox       bool         `json:"is_sandbox"`
		Cast            []hashMember `json:"cast"`
	}{StreamSessionID: strings.TrimSpace(streamSessionID), IsSandbox: isSandbox, Cast: cast})
	if err != nil {
		return "", fmt.Errorf("hash AI runtime start request: %w", err)
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func validateRuntimeProducts(products []domain.AIRuntimeProduct) error {
	seen := make(map[string]struct{}, len(products))
	for _, product := range products {
		id := strings.TrimSpace(product.ID)
		name := strings.TrimSpace(product.Name)
		if id == "" || name == "" {
			return fmt.Errorf("%w: every product requires id and name", domain.ErrValidation)
		}
		if utf8.RuneCountInString(id) > maxRuntimeProductIDLength {
			return fmt.Errorf("%w: product id exceeds %d characters", domain.ErrValidation, maxRuntimeProductIDLength)
		}
		if utf8.RuneCountInString(name) > maxRuntimeProductNameLength {
			return fmt.Errorf("%w: product name exceeds %d characters", domain.ErrValidation, maxRuntimeProductNameLength)
		}
		if _, exists := seen[id]; exists {
			return fmt.Errorf("%w: duplicate product id %q", domain.ErrValidation, id)
		}
		seen[id] = struct{}{}
		if utf8.RuneCountInString(product.Description) > maxRuntimeDescriptionLength {
			return fmt.Errorf("%w: product description exceeds %d characters", domain.ErrValidation, maxRuntimeDescriptionLength)
		}
		if utf8.RuneCountInString(product.Promotion) > maxRuntimePromotionLength {
			return fmt.Errorf("%w: product promotion exceeds %d characters", domain.ErrValidation, maxRuntimePromotionLength)
		}
		if len(product.Colors) > maxRuntimeVariantOptions {
			return fmt.Errorf("%w: product colors exceeds %d items", domain.ErrValidation, maxRuntimeVariantOptions)
		}
		if len(product.Sizes) > maxRuntimeVariantOptions {
			return fmt.Errorf("%w: product sizes exceeds %d items", domain.ErrValidation, maxRuntimeVariantOptions)
		}
		if utf8.RuneCountInString(product.Material) > maxRuntimeMaterialLength {
			return fmt.Errorf("%w: product material exceeds %d characters", domain.ErrValidation, maxRuntimeMaterialLength)
		}
		if utf8.RuneCountInString(product.Shipping) > maxRuntimeShippingLength {
			return fmt.Errorf("%w: product shipping exceeds %d characters", domain.ErrValidation, maxRuntimeShippingLength)
		}
		if utf8.RuneCountInString(product.Warranty) > maxRuntimeWarrantyLength {
			return fmt.Errorf("%w: product warranty exceeds %d characters", domain.ErrValidation, maxRuntimeWarrantyLength)
		}
		if utf8.RuneCountInString(product.RefImage) > maxRuntimeReferenceURLLength {
			return fmt.Errorf("%w: product ref_image exceeds %d characters", domain.ErrValidation, maxRuntimeReferenceURLLength)
		}
		if len(product.Features) > maxRuntimeProductFeatures {
			return fmt.Errorf("%w: product features exceeds %d items", domain.ErrValidation, maxRuntimeProductFeatures)
		}
		if product.Price != nil && *product.Price < 0 {
			return fmt.Errorf("%w: product price cannot be negative", domain.ErrValidation)
		}
		if product.OriginalPrice != nil && *product.OriginalPrice < 0 {
			return fmt.Errorf("%w: product original_price cannot be negative", domain.ErrValidation)
		}
		if product.StockTotal != nil && *product.StockTotal < 0 {
			return fmt.Errorf("%w: product stock_total cannot be negative", domain.ErrValidation)
		}
	}
	return nil
}

func runtimeStringLengthBetween(value string, minLength, maxLength int) bool {
	length := utf8.RuneCountInString(value)
	return length >= minLength && length <= maxLength
}

func normalizeAvatarScope(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "half"
	}
	return value
}

func validAvatarScope(value string) bool {
	return value == "half" || value == "full"
}

func sanitizeRuntimeError(err error) string {
	if err == nil {
		return ""
	}
	message := strings.TrimSpace(err.Error())
	if len(message) > 1000 {
		message = message[:1000]
	}
	return message
}

func isRuntimeNotFound(err error) bool {
	var runtimeErr *AIRuntimeHTTPError
	return errors.As(err, &runtimeErr) && runtimeErr.StatusCode == 404
}
