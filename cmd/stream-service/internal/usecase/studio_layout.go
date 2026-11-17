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
	return validateStageObject("playback layout", *layout)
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
