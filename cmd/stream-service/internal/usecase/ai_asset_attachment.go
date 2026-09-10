package usecase

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

const (
	autoAttachActorID     = "system"
	defaultAIBGMVolume    = 0.75
	defaultAIAudioVolume  = 1.0
	defaultAIVisualVolume = 1.0
)

type aiAttachPlan struct {
	ShouldAttach bool
	SkipReason   string
	Request      domain.AttachAssetRequest
}

func validateAIArtifactReadyPayload(req domain.AIArtifactReadyPayload) error {
	if strings.TrimSpace(req.TenantID) == "" {
		return fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	if strings.TrimSpace(req.SessionID) == "" {
		return fmt.Errorf("%w: session_id is required", domain.ErrValidation)
	}
	if strings.TrimSpace(req.ArtifactID) == "" {
		return fmt.Errorf("%w: artifact_id is required", domain.ErrValidation)
	}
	if req.Type != "" && !req.Type.Valid() {
		return fmt.Errorf("%w: invalid artifact type %q", domain.ErrValidation, req.Type)
	}
	if req.Role != "" && !req.Role.Valid() {
		return fmt.Errorf("%w: invalid asset role %q", domain.ErrValidation, req.Role)
	}
	return nil
}

func buildAIAttachPlan(req domain.AIArtifactReadyPayload, artifact *domain.GenerationArtifact) (aiAttachPlan, error) {
	if req.AutoAttach != nil && !*req.AutoAttach {
		return aiAttachPlan{SkipReason: "auto_attach_disabled"}, nil
	}

	role, attachable, err := resolveAIAttachRole(req, artifact)
	if err != nil {
		return aiAttachPlan{}, err
	}
	if !attachable {
		return aiAttachPlan{SkipReason: "artifact_type_not_playable"}, nil
	}

	sortOrder := resolveAISortOrder(req, artifact, role)
	playback := resolveAIPlaybackConfig(req, artifact, role)
	return aiAttachPlan{
		ShouldAttach: true,
		Request: domain.AttachAssetRequest{
			ArtifactID:     artifact.ID,
			Role:           role,
			SortOrder:      &sortOrder,
			PlaybackConfig: &playback,
		},
	}, nil
}

func resolveAIAttachRole(req domain.AIArtifactReadyPayload, artifact *domain.GenerationArtifact) (domain.SessionAssetRole, bool, error) {
	if req.Role != "" {
		return req.Role, true, nil
	}
	if role := aiMetadataRole(artifact.Metadata); role != "" {
		return role, true, nil
	}

	switch artifact.Type {
	case domain.ArtifactTypeVideo:
		if aiMetadataBool(artifact.Metadata, "is_background", "background", "video.is_background", "playback.background") {
			return domain.RoleBackground, true, nil
		}
		if aiMetadataBool(artifact.Metadata, "is_overlay", "overlay", "video.is_overlay", "playback.overlay") {
			return domain.RoleOverlay, true, nil
		}
		switch strings.ToLower(aiMetadataString(artifact.Metadata, "clip_type", "scene_type", "video.clip_type")) {
		case "intro":
			return domain.RoleIntro, true, nil
		case "outro":
			return domain.RoleOutro, true, nil
		case "product", "product_showcase", "showcase":
			return domain.RoleProductShowcase, true, nil
		case "background", "idle":
			return domain.RoleBackground, true, nil
		case "overlay", "avatar_overlay":
			return domain.RoleOverlay, true, nil
		default:
			return domain.RolePrimaryVideo, true, nil
		}
	case domain.ArtifactTypeFrame:
		return domain.RoleOverlay, true, nil
	case domain.ArtifactTypeImage:
		if aiMetadataBool(artifact.Metadata, "is_product", "product_showcase", "image.product_showcase") {
			return domain.RoleProductShowcase, true, nil
		}
		return domain.RoleBackground, true, nil
	case domain.ArtifactTypeAudio:
		return domain.RoleAudioTrack, true, nil
	case domain.ArtifactTypeThumbnail:
		return domain.RoleThumbnail, true, nil
	case domain.ArtifactTypeText:
		return "", false, nil
	default:
		return "", false, fmt.Errorf("%w: unsupported artifact type %q", domain.ErrValidation, artifact.Type)
	}
}

func aiMetadataRole(metadata map[string]any) domain.SessionAssetRole {
	value := aiMetadataString(metadata,
		"role",
		"asset_role",
		"session_asset_role",
		"timeline.role",
		"playback.role",
	)
	if value == "" {
		return ""
	}
	role := domain.SessionAssetRole(strings.TrimSpace(value))
	if role.Valid() {
		return role
	}
	return ""
}

func resolveAISortOrder(req domain.AIArtifactReadyPayload, artifact *domain.GenerationArtifact, role domain.SessionAssetRole) int {
	if req.SortOrder != nil {
		return *req.SortOrder
	}
	if sortOrder := aiMetadataIntPtr(artifact.Metadata, "sort_order", "timeline.sort_order", "playback.sort_order"); sortOrder != nil {
		return *sortOrder
	}

	base := map[domain.SessionAssetRole]int{
		domain.RoleBackground:      0,
		domain.RoleIntro:           10_000,
		domain.RolePrimaryVideo:    20_000,
		domain.RoleProductShowcase: 30_000,
		domain.RoleOverlay:         40_000,
		domain.RoleAudioTrack:      50_000,
		domain.RoleOutro:           90_000,
		domain.RoleThumbnail:       100_000,
	}[role]

	offset := 0
	if artifact.TimestampMS != nil {
		offset = *artifact.TimestampMS
	} else if artifact.FrameIndex != nil {
		offset = *artifact.FrameIndex
	} else if timestamp := aiMetadataIntPtr(artifact.Metadata, "timestamp_ms", "time_ms", "timeline.timestamp_ms"); timestamp != nil {
		offset = *timestamp
	}
	return base + maxAIInt(0, offset)
}

func resolveAIPlaybackConfig(req domain.AIArtifactReadyPayload, artifact *domain.GenerationArtifact, role domain.SessionAssetRole) domain.PlaybackConfig {
	cfg := domain.PlaybackConfig{
		Autoplay: true,
		Volume:   defaultAIVisualVolume,
	}

	if artifact.Type == domain.ArtifactTypeAudio {
		cfg.Volume = defaultAIAudioVolume
		cfg.DuckingEnabled = true
		cfg.DuckingLevel = 0.28
		cfg.FadeMS = 320
	}
	if role == domain.RoleBackground || isAIBackgroundAudio(artifact) {
		cfg.Loop = true
		if artifact.Type == domain.ArtifactTypeAudio {
			cfg.Volume = defaultAIBGMVolume
		}
	}
	if role == domain.RoleThumbnail {
		cfg.Autoplay = false
	}

	if startOffset := aiMetadataIntPtr(artifact.Metadata, "start_offset_ms", "start_ms", "timeline.start_ms", "playback.start_offset_ms"); startOffset != nil {
		cfg.StartOffsetMS = maxAIInt(0, *startOffset)
	} else if artifact.TimestampMS != nil {
		cfg.StartOffsetMS = maxAIInt(0, *artifact.TimestampMS)
	}
	if volume := aiMetadataFloat(artifact.Metadata, "volume", "volume_level", "audio.volume", "playback.volume"); volume > 0 {
		if volume > 1 {
			volume = volume / 100
		}
		cfg.Volume = clampAIFloat(volume, 0, 1)
	}
	if loop := aiMetadataBoolPtr(artifact.Metadata, "loop", "playback.loop"); loop != nil {
		cfg.Loop = *loop
	}
	if autoplay := aiMetadataBoolPtr(artifact.Metadata, "autoplay", "playback.autoplay"); autoplay != nil {
		cfg.Autoplay = *autoplay
	}

	if req.PlaybackConfig != nil {
		cfg = mergeAIPlaybackConfig(cfg, *req.PlaybackConfig)
	}
	return cfg
}

func mergeAIPlaybackConfig(base, override domain.PlaybackConfig) domain.PlaybackConfig {
	base.Loop = override.Loop
	base.Autoplay = override.Autoplay
	if override.Volume > 0 {
		base.Volume = clampAIFloat(override.Volume, 0, 1)
	}
	if override.StartOffsetMS > 0 {
		base.StartOffsetMS = override.StartOffsetMS
	}
	if override.DuckingEnabled || override.DuckingLevel > 0 || override.FadeMS > 0 {
		base.DuckingEnabled = override.DuckingEnabled
		if override.DuckingLevel > 0 {
			base.DuckingLevel = clampAIFloat(override.DuckingLevel, 0, 1)
		}
		if override.FadeMS > 0 {
			base.FadeMS = maxAIInt(0, override.FadeMS)
		}
	}
	return base
}

func isAIBackgroundAudio(artifact *domain.GenerationArtifact) bool {
	if artifact.Type != domain.ArtifactTypeAudio {
		return false
	}
	return aiMetadataBool(artifact.Metadata,
		"is_background",
		"background",
		"background_music",
		"audio.is_background",
		"audio.background_music",
		"playback.background_music",
	)
}

func aiMetadataAny(metadata map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, ok := aiNestedMetadata(metadata, key); ok {
			return value
		}
	}
	return nil
}

func aiNestedMetadata(metadata map[string]any, path string) (any, bool) {
	if len(metadata) == 0 || path == "" {
		return nil, false
	}
	parts := strings.Split(path, ".")
	var current any = metadata
	for _, part := range parts {
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		current, ok = object[part]
		if !ok {
			return nil, false
		}
	}
	return current, true
}

func aiMetadataIntPtr(metadata map[string]any, keys ...string) *int {
	value := aiIntFromAny(aiMetadataAny(metadata, keys...))
	if value == 0 {
		return nil
	}
	return &value
}

func aiMetadataString(metadata map[string]any, keys ...string) string {
	switch value := aiMetadataAny(metadata, keys...).(type) {
	case string:
		return strings.TrimSpace(value)
	default:
		return ""
	}
}

func aiMetadataFloat(metadata map[string]any, keys ...string) float64 {
	return aiFloatFromAny(aiMetadataAny(metadata, keys...))
}

func aiMetadataBool(metadata map[string]any, keys ...string) bool {
	value := aiMetadataBoolPtr(metadata, keys...)
	return value != nil && *value
}

func aiMetadataBoolPtr(metadata map[string]any, keys ...string) *bool {
	value := aiMetadataAny(metadata, keys...)
	switch typed := value.(type) {
	case bool:
		return &typed
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(typed))
		if err == nil {
			return &parsed
		}
	case int:
		parsed := typed != 0
		return &parsed
	case float64:
		parsed := typed != 0
		return &parsed
	}
	return nil
}

func aiIntFromAny(value any) int {
	switch typed := value.(type) {
	case int:
		return typed
	case int32:
		return int(typed)
	case int64:
		return int(typed)
	case float32:
		return int(math.Round(float64(typed)))
	case float64:
		return int(math.Round(typed))
	case string:
		parsed, _ := strconv.Atoi(strings.TrimSpace(typed))
		return parsed
	default:
		return 0
	}
}

func aiFloatFromAny(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case float32:
		return float64(typed)
	case int:
		return float64(typed)
	case int32:
		return float64(typed)
	case int64:
		return float64(typed)
	case string:
		parsed, _ := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return parsed
	default:
		return 0
	}
}

func maxAIInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampAIFloat(value, minValue, maxValue float64) float64 {
	if value < minValue {
		return minValue
	}
	if value > maxValue {
		return maxValue
	}
	return value
}
