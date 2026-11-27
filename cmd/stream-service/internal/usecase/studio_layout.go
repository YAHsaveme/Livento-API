package usecase

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// studioLayoutMetadataKey holds the owner's avatar / order-tag placement inside stream_sessions.metadata.
const studioLayoutMetadataKey = "studio_layout"

// Limits of a StageObject, in percent of the frame (rotation in degrees). Centres may sit a little outside the frame so
// an object can be dragged partly off-canvas; widths stay within 2x the frame.
const (
	layoutPosMin      = -20.0
	layoutPosMax      = 120.0
	layoutWidthMin    = 2.0
	layoutWidthMax    = 200.0
	layoutRotationMax = 180.0
	layoutZMax        = 99
)

// validateStageObject rejects NaN/Inf and out-of-range values. label names the object in the error message.
func validateStageObject(label string, o domain.StageObject) error {
	for _, field := range []struct {
		name     string
		value    float64
		min, max float64
	}{
		{"x_pct", o.XPct, layoutPosMin, layoutPosMax},
		{"y_pct", o.YPct, layoutPosMin, layoutPosMax},
		{"w_pct", o.WPct, layoutWidthMin, layoutWidthMax},
		{"rotation_deg", o.RotationDeg, -layoutRotationMax, layoutRotationMax},
	} {
		if math.IsNaN(field.value) || math.IsInf(field.value, 0) || field.value < field.min || field.value > field.max {
			return fmt.Errorf("%w: %s %s must be between %g and %g", domain.ErrValidation, label, field.name, field.min, field.max)
		}
	}
	if o.Z < 0 || o.Z > layoutZMax {
		return fmt.Errorf("%w: %s z must be between 0 and %d", domain.ErrValidation, label, layoutZMax)
	}
	return nil
}

// Limits of a crop (percent of the source picture per edge) and of a full-frame fit. At least 10% of the picture stays
// visible on each axis.
const (
	cropEdgeMax   = 90.0
	cropAxisMax   = 90.0
	fitZoomMin    = 1.0
	fitZoomMax    = 4.0
	fitFocusMax   = 100.0
	fitModeCover  = "cover"
	fitModeFitAll = "contain"
)

func outside(value, low, high float64) bool {
	return math.IsNaN(value) || math.IsInf(value, 0) || value < low || value > high
}

// validateStageCrop checks an asset's optional crop.
func validateStageCrop(label string, crop *domain.StageCrop) error {
	if crop == nil {
		return nil
	}
	for _, field := range []struct {
		name  string
		value float64
	}{{"left_pct", crop.LeftPct}, {"top_pct", crop.TopPct}, {"right_pct", crop.RightPct}, {"bottom_pct", crop.BottomPct}} {
		if outside(field.value, 0, cropEdgeMax) {
			return fmt.Errorf("%w: %s crop %s must be between 0 and %g", domain.ErrValidation, label, field.name, cropEdgeMax)
		}
	}
	if crop.LeftPct+crop.RightPct > cropAxisMax || crop.TopPct+crop.BottomPct > cropAxisMax {
		return fmt.Errorf("%w: %s crop must keep at least %g%% of the picture on each axis", domain.ErrValidation, label, 100-cropAxisMax)
	}
	return nil
}

// validateFrameFit checks the optional full-frame fit of a background or overlay (playback_config.fit).
func validateFrameFit(fit *domain.FrameFit) error {
	if fit == nil {
		return nil
	}
	if fit.Mode != fitModeCover && fit.Mode != fitModeFitAll {
		return fmt.Errorf("%w: playback fit mode must be cover or contain", domain.ErrValidation)
	}
	if outside(fit.Zoom, fitZoomMin, fitZoomMax) {
		return fmt.Errorf("%w: playback fit zoom must be between %g and %g", domain.ErrValidation, fitZoomMin, fitZoomMax)
	}
	if fit.FocusXPct == nil || fit.FocusYPct == nil {
		return fmt.Errorf("%w: playback fit focus_x_pct and focus_y_pct are required", domain.ErrValidation)
	}
	if outside(*fit.FocusXPct, 0, fitFocusMax) || outside(*fit.FocusYPct, 0, fitFocusMax) {
		return fmt.Errorf("%w: playback fit focus must be between 0 and %g", domain.ErrValidation, fitFocusMax)
	}
	return nil
}

// validateAssetLayout checks the optional placement of an overlay/sticker/image asset (playback_config.layout).
func validateAssetLayout(layout *domain.StageObject) error {
	if layout == nil {
		return nil
	}
	switch layout.Kind {
	case "", "overlay", "sticker", "image":
	default:
		return fmt.Errorf("%w: playback layout kind must be overlay, sticker or image", domain.ErrValidation)
	}
	if err := validateStageObject("playback layout", *layout); err != nil {
		return err
	}
	return validateStageCrop("playback layout", layout.Crop)
}

// validateAssetFraming checks layout and fit together: a placed asset is not full-frame, so it cannot also carry a fit.
func validateAssetFraming(config domain.PlaybackConfig) error {
	if config.Layout != nil && config.Fit != nil {
		return fmt.Errorf("%w: playback layout and fit cannot both be set", domain.ErrValidation)
	}
	if err := validateAssetLayout(config.Layout); err != nil {
		return err
	}
	return validateFrameFit(config.Fit)
}

// validateStudioLayoutMetadata checks metadata.studio_layout when present: only the avatar and order_tag keys, each a
// valid StageObject without a kind.
func validateStudioLayoutMetadata(metadata map[string]any) error {
	raw, ok := metadata[studioLayoutMetadataKey]
	if !ok {
		return nil
	}
	layout, err := decodeStudioLayout(raw, true)
	if err != nil {
		return fmt.Errorf("%w: studio_layout must be an object with optional avatar and order_tag placements", domain.ErrValidation)
	}
	for _, item := range []struct {
		name   string
		object *domain.StageObject
	}{{"avatar", layout.Avatar}, {"order_tag", layout.OrderTag}} {
		if item.object == nil {
			continue
		}
		label := studioLayoutMetadataKey + "." + item.name
		if item.object.Kind != "" {
			return fmt.Errorf("%w: %s does not take a kind", domain.ErrValidation, label)
		}
		if item.object.Crop != nil {
			return fmt.Errorf("%w: %s does not take a crop", domain.ErrValidation, label)
		}
		if err := validateStageObject(label, *item.object); err != nil {
			return err
		}
	}
	return nil
}

func decodeStudioLayout(raw any, strict bool) (domain.StudioLayout, error) {
	var layout domain.StudioLayout
	encoded, err := json.Marshal(raw)
	if err != nil {
		return layout, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	if strict {
		decoder.DisallowUnknownFields()
	}
	return layout, decoder.Decode(&layout)
}

// studioLayoutFromMetadata is the read side: the database is not trusted, so every value is clamped into range and an
// unreadable value counts as "no layout" (the session keeps today's picture).
func studioLayoutFromMetadata(metadata map[string]any) *domain.StudioLayout {
	raw, ok := metadata[studioLayoutMetadataKey]
	if !ok {
		return nil
	}
	layout, err := decodeStudioLayout(raw, false)
	if err != nil {
		return nil
	}
	layout.Avatar, layout.OrderTag = clampStageObject(layout.Avatar), clampStageObject(layout.OrderTag)
	if layout.Avatar == nil && layout.OrderTag == nil {
		return nil
	}
	return &layout
}

func hasStudioLayout(metadata map[string]any) bool {
	return studioLayoutFromMetadata(metadata) != nil
}

func clampStageObject(o *domain.StageObject) *domain.StageObject {
	if o == nil {
		return nil
	}
	return &domain.StageObject{
		XPct:        max(layoutPosMin, min(layoutPosMax, o.XPct)),
		YPct:        max(layoutPosMin, min(layoutPosMax, o.YPct)),
		WPct:        max(layoutWidthMin, min(layoutWidthMax, o.WPct)),
		RotationDeg: max(-layoutRotationMax, min(layoutRotationMax, o.RotationDeg)),
		Z:           max(0, min(layoutZMax, o.Z)),
	}
}
