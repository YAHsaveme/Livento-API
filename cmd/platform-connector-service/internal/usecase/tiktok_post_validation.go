package usecase

import (
	"fmt"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
	"slices"
	"unicode/utf16"
)

// Recheck the creator's current choices just before asking TikTok to create a post.
func validateTikTokPostInfo(info domain.TikTokPostInfo, creator *tiktok.CreatorInfo) error {
	if creator == nil || !slices.Contains(creator.PrivacyLevelOptions, info.PrivacyLevel) {
		return fmt.Errorf("%w: choose a privacy level currently allowed by this TikTok account", domain.ErrValidation)
	}
	if len(utf16.Encode([]rune(info.Title))) > 2200 {
		return fmt.Errorf("%w: caption exceeds 2200 UTF-16 units", domain.ErrValidation)
	}
	if info.VideoCoverTimestampMS < 0 {
		return fmt.Errorf("%w: video cover timestamp must not be negative", domain.ErrValidation)
	}
	if info.BrandContentToggle != nil && *info.BrandContentToggle && info.PrivacyLevel == tiktok.PrivacySelfOnly {
		return fmt.Errorf("%w: branded content cannot use SELF_ONLY privacy", domain.ErrValidation)
	}
	for _, choice := range []struct {
		name     string
		blocked  bool
		disabled *bool
	}{
		{"comments", creator.CommentDisabled, info.DisableComment},
		{"duet", creator.DuetDisabled, info.DisableDuet},
		{"stitch", creator.StitchDisabled, info.DisableStitch},
	} {
		if choice.blocked && choice.disabled != nil && !*choice.disabled {
			return fmt.Errorf("%w: %s are disabled by the TikTok account", domain.ErrValidation, choice.name)
		}
	}
	return nil
}
