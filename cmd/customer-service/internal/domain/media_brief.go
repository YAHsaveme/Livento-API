package domain

import (
	"net/url"
	"strings"
)

// MediaBrief holds the optional brief fields shared by photo and video orders (2026-11-10). They live inside the existing
// `form` JSONB column, so no migration is needed. Every field is optional here: an old Web that does not send them still
// works; the Web form is what makes the important ones required. Choice fields store a code, never a label.
type MediaBrief struct {
	FormVersion     int      `json:"form_version,omitempty"` // 1 or absent: this (v1) form
	SellingPoints   string   `json:"selling_points,omitempty"`
	ColorsMaterials string   `json:"colors_materials,omitempty"`
	Background      string   `json:"background,omitempty"`
	Lighting        string   `json:"lighting,omitempty"`
	Tone            string   `json:"tone,omitempty"`
	ModelType       string   `json:"model_type,omitempty"`
	OverlayText     string   `json:"overlay_text,omitempty"`
	OverlayPosition string   `json:"overlay_position,omitempty"`
	LogoMode        string   `json:"logo_mode,omitempty"`
	AvoidOptions    []string `json:"avoid_options,omitempty"`
	ReferenceURLs   []string `json:"reference_urls,omitempty"`
}

func codeSet(codes ...string) map[string]bool {
	m := make(map[string]bool, len(codes))
	for _, c := range codes {
		m[c] = true
	}
	return m
}

var (
	backgrounds    = codeSet("white", "solid_color", "indoor", "outdoor", "luxury", "ai_choose")
	lightings      = codeSet("soft_natural", "bright_studio", "warm", "dramatic", "ai_choose")
	tones          = codeSet("bright_fresh", "warm", "cool", "pastel", "dark_luxury", "ai_choose")
	modelTypes     = codeSet("none", "hands_only", "female", "male", "ai_choose")
	overlayPlaces  = codeSet("top", "center", "bottom", "ai_choose")
	logoModes      = codeSet("none", "keep_on_product", "add_logo")
	avoidChoices   = codeSet("wrong_color", "cut_logo", "add_text", "heavy_effects", "change_shape", "add_props", "retouch_skin")
	imageRoles     = codeSet("cover", "detail", "lifestyle", "banner", "mixed")
	inputAngles    = codeSet("front", "back", "side", "top", "detail", "in_use", "packaging")
	videoDurations = map[int]bool{10: true, 15: true, 20: true, 30: true, 45: true, 60: true}
	videoPaces     = codeSet("slow", "medium", "fast")
	videoMusic     = codeSet("none", "upbeat", "calm", "trendy", "luxury", "ai_choose")
	videoVoices    = codeSet("none", "female", "male", "ai_choose")
	onOff          = codeSet("on", "off")
)

func (b *MediaBrief) validate() error {
	for _, f := range []struct {
		name string
		v    *string
		max  int
	}{{"form.selling_points", &b.SellingPoints, 500}, {"form.colors_materials", &b.ColorsMaterials, 300}, {"form.overlay_text", &b.OverlayText, 300}} {
		if err := text(f.name, f.v, f.max, false); err != nil {
			return err
		}
	}
	for _, e := range []struct {
		name, v string
		allowed map[string]bool
	}{
		{"form.background", b.Background, backgrounds}, {"form.lighting", b.Lighting, lightings}, {"form.tone", b.Tone, tones},
		{"form.model_type", b.ModelType, modelTypes}, {"form.overlay_position", b.OverlayPosition, overlayPlaces},
		{"form.logo_mode", b.LogoMode, logoModes},
	} {
		if err := choiceOf(e.name, e.v, e.allowed); err != nil {
			return err
		}
	}
	if err := multiOf("form.avoid_options", &b.AvoidOptions, avoidChoices); err != nil {
		return err
	}
	if err := validateURLs(b.ReferenceURLs); err != nil {
		return err
	}
	return nil
}

// oneOf accepts an empty value (field not filled) or one of the allowed codes.
func choiceOf(name, v string, allowed map[string]bool) error {
	if v != "" && !allowed[v] {
		return fieldErr(name, "is not an allowed choice")
	}
	return nil
}

// multiOf checks every code is allowed and unique; an empty list is dropped so the stored form stays compact.
func multiOf(name string, v *[]string, allowed map[string]bool) error {
	seen := map[string]bool{}
	for _, c := range *v {
		if !allowed[c] || seen[c] {
			return fieldErr(name, "has an unknown or repeated choice")
		}
		seen[c] = true
	}
	if len(*v) == 0 {
		*v = nil
	}
	return nil
}

// validateURLs trims the links in place: at most 5, each an http(s) URL of at most 500 characters without credentials.
func validateURLs(urls []string) error {
	if len(urls) > 5 {
		return fieldErr("form.reference_urls", "at most 5 links")
	}
	for i, raw := range urls {
		raw = strings.TrimSpace(raw)
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || len(raw) > 500 {
			return fieldErr("form.reference_urls", "each link must be an http(s) URL of at most 500 characters")
		}
		urls[i] = raw
	}
	return nil
}
