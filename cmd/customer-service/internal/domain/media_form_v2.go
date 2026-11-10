package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// Form v2 (2026-11-10, contract MEDIA_FORM_V2_CONTRACT_2026-11-10.md). Opt-in with form.form_version = 2; a form without it
// (or with 1) runs the unchanged v1 path in ParseMediaForm. Everything lives in the form JSONB: no migration.

const (
	FormVersion2 = 2
	ScriptMin    = 20
	ScriptMax    = 250
	// MaxExtraInputs is the number of side files an order may hold besides its product photos: 3 reference photos, 1 logo, 1 video.
	MaxExtraInputs = 5
)

func ordered(codes ...string) []string { return codes }

var (
	FormCategories = ordered("Thời trang", "Mỹ phẩm, làm đẹp", "Đồ gia dụng, nhà bếp", "Điện tử, phụ kiện", "Thực phẩm, đồ uống", "Mẹ và bé", "Nội thất, trang trí", "Thể thao, sức khỏe", "Khác")
	// FashionCategories are the categories where mannequin / flat_lay / hanger make sense.
	FashionCategories   = ordered("Thời trang")
	presentationBase    = ordered("product_only", "hands", "model_female", "model_male", "team_choice")
	presentationFashion = ordered("mannequin", "flat_lay", "hanger")
	StylePresets        = ordered("white_clean", "bright_modern", "warm_cozy", "luxury_dark", "pastel_cute", "natural_outdoor", "team_choice")
	VideoTypes          = ordered("intro", "demo", "creative_ad", "closeup", "team_choice")
	OpeningStyles       = ordered("problem_solution", "feature_first", "before_after", "unboxing_closeup", "lifestyle_use", "team_choice")
	AudioModes          = ordered("silent", "music_only", "voiceover_music", "voiceover_only")
	CTATypes            = ordered("buy_now", "message_shop", "follow_shop", "see_more", "promo", "custom", "none", "team_choice")
	VoicesV2            = ordered("female_north", "female_south", "male_north", "male_south", "team_choice", "none", "female", "male", "ai_choose")
	ScriptModes         = ordered("team_writes", "customer_provides")
	ImageRolesV2        = ordered("cover", "detail", "lifestyle", "mixed", "banner")

	categorySet     = codeSet(FormCategories...)
	fashionSet      = codeSet(FashionCategories...)
	presentationSet = codeSet(append(append([]string{}, presentationBase...), presentationFashion...)...)
	fashionOnlySet  = codeSet(presentationFashion...)
	stylePresetSet  = codeSet(StylePresets...)
	videoTypeSet    = codeSet(VideoTypes...)
	openingSet      = codeSet(OpeningStyles...)
	audioSet        = codeSet(AudioModes...)
	ctaTypeSet      = codeSet(CTATypes...)
	voiceV2Set      = codeSet(VoicesV2...)
	scriptModeSet   = codeSet(ScriptModes...)
	imageRoleV2Set  = codeSet(ImageRolesV2...)

	// styleDerived is the dual-write of a style preset into the v1 background/lighting/tone codes (all valid v1 codes).
	styleDerived = map[string][3]string{
		"white_clean": {"white", "bright_studio", "bright_fresh"}, "bright_modern": {"indoor", "soft_natural", "bright_fresh"},
		"warm_cozy": {"indoor", "warm", "warm"}, "luxury_dark": {"luxury", "dramatic", "dark_luxury"},
		"pastel_cute": {"solid_color", "soft_natural", "pastel"}, "natural_outdoor": {"outdoor", "soft_natural", "bright_fresh"},
		"team_choice": {"ai_choose", "ai_choose", "ai_choose"},
	}
	modelDerived = map[string]string{"product_only": "none", "hands": "hands_only", "model_female": "female", "model_male": "male", "team_choice": "ai_choose",
		"mannequin": "none", "flat_lay": "none", "hanger": "none"}
)

// PlacementRatio is one row of the purpose -> placement -> default aspect ratio matrix; the first row is the default placement.
type PlacementRatio struct {
	Placement   string `json:"placement"`
	AspectRatio string `json:"aspect_ratio"`
}

var placementMatrix = map[string]map[string][]PlacementRatio{
	"shopee":   {MediaTypePhoto: {{"listing", "1:1"}}, MediaTypeVideo: {{"listing", "9:16"}}},
	"tiktok":   {MediaTypePhoto: {{"listing", "1:1"}}, MediaTypeVideo: {{"listing", "9:16"}}},
	"facebook": {MediaTypePhoto: {{"feed", "4:5"}, {"story", "9:16"}, {"banner", "16:9"}}, MediaTypeVideo: {{"feed", "4:5"}, {"story", "9:16"}}},
	"web":      {MediaTypePhoto: {{"listing", "1:1"}, {"banner", "16:9"}}, MediaTypeVideo: {{"listing", "1:1"}, {"banner", "16:9"}}},
	"ads":      {MediaTypePhoto: {{"feed", "4:5"}, {"story", "9:16"}, {"banner", "16:9"}}, MediaTypeVideo: {{"feed", "4:5"}, {"story", "9:16"}}},
	"other": {MediaTypePhoto: {{"listing", "1:1"}, {"feed", "4:5"}, {"story", "9:16"}, {"banner", "16:9"}},
		MediaTypeVideo: {{"listing", "1:1"}, {"feed", "4:5"}, {"story", "9:16"}, {"banner", "16:9"}}},
}

// MixAllocation splits a "mixed" photo order into image roles; the three counts must add up to the quantity.
type MixAllocation struct {
	Cover     int `json:"cover"`
	Detail    int `json:"detail"`
	Lifestyle int `json:"lifestyle"`
}

// formV2 is photo and video together: a field of the other type is dropped, never an error (contract D1). The server-written
// and the retired v1 fields are declared only so a client that sends them gets a named field error.
type formV2 struct {
	FormVersion        int            `json:"form_version"`
	RightsConfirmed    bool           `json:"rights_confirmed"`
	ProductName        string         `json:"product_name"`
	ProductType        string         `json:"product_type"`
	SellingPoints      string         `json:"selling_points"`
	ColorsMaterials    string         `json:"colors_materials"`
	ProductSize        string         `json:"product_size,omitempty"`
	PresentationType   string         `json:"presentation_type,omitempty"`
	Purpose            string         `json:"purpose"`
	Placement          string         `json:"placement"`
	AspectRatio        string         `json:"aspect_ratio"`
	PrimaryFileID      string         `json:"primary_file_id,omitempty"`
	MinInputSidePx     *int           `json:"min_input_side_px,omitempty"`
	StylePreset        string         `json:"style_preset,omitempty"`
	ReferenceFileIDs   []string       `json:"reference_file_ids,omitempty"`
	ReferenceURLs      []string       `json:"reference_urls,omitempty"`
	StyleNotes         string         `json:"style_notes,omitempty"`
	OverlayText        string         `json:"overlay_text,omitempty"`
	OverlayPosition    string         `json:"overlay_position,omitempty"`
	LogoMode           string         `json:"logo_mode,omitempty"`
	LogoFileID         string         `json:"logo_file_id,omitempty"`
	AvoidOptions       []string       `json:"avoid_options,omitempty"`
	CustomerNotes      string         `json:"customer_notes,omitempty"`
	ImageRole          string         `json:"image_role,omitempty"`
	MixAllocation      *MixAllocation `json:"mix_allocation,omitempty"`
	DurationSeconds    int            `json:"duration_seconds,omitempty"`
	VideoType          string         `json:"video_type,omitempty"`
	OpeningStyle       string         `json:"opening_style,omitempty"`
	OpeningScene       string         `json:"opening_scene,omitempty"`
	Pace               string         `json:"pace,omitempty"`
	AudioMode          string         `json:"audio_mode,omitempty"`
	Music              string         `json:"music,omitempty"`
	Voice              string         `json:"voice,omitempty"`
	ScriptMode         string         `json:"script_mode,omitempty"`
	ScriptText         string         `json:"script_text,omitempty"`
	Subtitles          string         `json:"subtitles,omitempty"`
	CTAType            string         `json:"cta_type,omitempty"`
	CTA                string         `json:"cta,omitempty"`
	ReferenceVideoFile string         `json:"reference_video_file_id,omitempty"`
	RiskFlags          []string       `json:"risk_flags,omitempty"`
	Background         string         `json:"background,omitempty"`
	Lighting           string         `json:"lighting,omitempty"`
	Tone               string         `json:"tone,omitempty"`
	ModelType          string         `json:"model_type,omitempty"`
	KeyMessage         string         `json:"key_message,omitempty"`
	MustKeepNotes      string         `json:"must_keep_notes,omitempty"`
	MustAvoid          string         `json:"must_avoid_notes,omitempty"`
	VoiceoverOrText    string         `json:"voiceover_or_text,omitempty"`
	InputAngles        []string       `json:"input_angles,omitempty"`
}

// FileSlots are the side files a v2 form names; the product photos travel in the body's file_ids.
type FileSlots struct {
	References []string
	Logo       string
	Video      string
}

func (s FileSlots) IDs() []string {
	out := append([]string{}, s.References...)
	for _, id := range []string{s.Logo, s.Video} {
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

// FormFileSlots reads the side-file ids out of a stored (already validated) form; v1 forms have none.
func FormFileSlots(form json.RawMessage) FileSlots {
	var f struct {
		Refs  []string `json:"reference_file_ids"`
		Logo  string   `json:"logo_file_id"`
		Video string   `json:"reference_video_file_id"`
	}
	_ = json.Unmarshal(form, &f)
	return FileSlots{References: f.Refs, Logo: f.Logo, Video: f.Video}
}

// SlotAccepts says whether an upload of the content type may fill the slot of the id: the logo is png, the reference video is
// mp4/mov, every other slot (product and reference photos) is jpeg/png/webp.
func (s FileSlots) SlotAccepts(id, contentType string) bool {
	switch {
	case id != "" && id == s.Logo:
		return contentType == "image/png"
	case id != "" && id == s.Video:
		_, ok := ReferenceVideoContentTypes[contentType]
		return ok
	}
	_, ok := InputContentTypes[contentType]
	return ok
}

// formVersionOf peeks form_version: 1 (or absent) -> v1, 2 -> v2. Not an object / bad JSON is left to the v1 decoder to report.
func formVersionOf(raw json.RawMessage) (int, error) {
	var peek map[string]json.RawMessage
	if json.Unmarshal(raw, &peek) != nil {
		return 1, nil
	}
	v, ok := peek["form_version"]
	if !ok {
		return 1, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(v)))
	if err != nil || (n != 1 && n != FormVersion2) {
		return 0, fieldErr("form.form_version", "must be 1 or 2")
	}
	return n, nil
}

// ParseMediaFormFor is ParseMediaForm with the order context v2 cross-checks need (quantity and the product photo ids).
func ParseMediaFormFor(orderType string, raw json.RawMessage, quantity int, fileIDs []string) (json.RawMessage, error) {
	if orderType != MediaTypePhoto && orderType != MediaTypeVideo {
		return nil, fieldErr("order_type", "must be photo or video")
	}
	ver, err := formVersionOf(raw)
	if err != nil {
		return nil, err
	}
	if ver == 1 {
		return parseMediaFormV1(orderType, raw)
	}
	f := &formV2{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(f); err != nil {
		return nil, fieldErr("form", "is not a valid "+orderType+" form: "+err.Error())
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return nil, fieldErr("form", "must be one JSON object")
	}
	if err := f.validate(orderType, quantity, fileIDs); err != nil {
		return nil, err
	}
	return json.Marshal(f)
}

func textRange(name string, v *string, min, max int, required bool) error {
	if err := text(name, v, max, required); err != nil {
		return err
	}
	if *v != "" && len([]rune(*v)) < min {
		return fieldErr(name, fmt.Sprintf("is shorter than %d characters", min))
	}
	return nil
}

func canonicalUUID(name, v string) error {
	if u, err := uuid.Parse(v); err != nil || u.String() != v {
		return fieldErr(name, "must be a canonical UUID")
	}
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func aspectOK(v string) bool {
	if !aspectRatioPattern.MatchString(v) {
		return false
	}
	w, h := 0, 0
	fmt.Sscanf(v, "%d:%d", &w, &h)
	return w <= 3*h && h <= 3*w
}

func (f *formV2) validate(orderType string, quantity int, fileIDs []string) error {
	video := orderType == MediaTypeVideo
	// Fields only the server may write, and the retired v1 fields: refused when the client fills them.
	for _, b := range []struct {
		name string
		v    string
	}{{"background", f.Background}, {"lighting", f.Lighting}, {"tone", f.Tone}, {"model_type", f.ModelType}, {"key_message", f.KeyMessage},
		{"must_keep_notes", f.MustKeepNotes}, {"must_avoid_notes", f.MustAvoid}, {"voiceover_or_text", f.VoiceoverOrText}} {
		if strings.TrimSpace(b.v) != "" {
			return fieldErr("form."+b.name, "is not accepted in form version 2")
		}
	}
	if len(f.InputAngles) > 0 {
		return fieldErr("form.input_angles", "is not accepted in form version 2")
	}
	f.Background, f.Lighting, f.Tone, f.ModelType, f.KeyMessage, f.MustKeepNotes, f.MustAvoid, f.VoiceoverOrText, f.InputAngles = "", "", "", "", "", "", "", "", nil
	f.RiskFlags, f.DurationSeconds = nil, 0

	if !f.RightsConfirmed {
		return fieldErr("form.rights_confirmed", "must be true")
	}
	for _, t := range []struct {
		name     string
		v        *string
		min, max int
		req      bool
	}{
		{"form.product_name", &f.ProductName, 1, 200, true}, {"form.selling_points", &f.SellingPoints, 5, 500, true},
		{"form.colors_materials", &f.ColorsMaterials, 2, 300, true}, {"form.product_size", &f.ProductSize, 1, 100, false},
		{"form.style_notes", &f.StyleNotes, 1, 1000, false}, {"form.overlay_text", &f.OverlayText, 1, 120, false},
		{"form.customer_notes", &f.CustomerNotes, 1, 1000, false}, {"form.opening_scene", &f.OpeningScene, 1, 300, false},
		{"form.script_text", &f.ScriptText, 1, ScriptMax, false}, {"form.cta", &f.CTA, 1, 100, false},
	} {
		if err := textRange(t.name, t.v, t.min, t.max, t.req); err != nil {
			return err
		}
	}
	// D5.3 category and presentation.
	f.ProductType = strings.TrimSpace(f.ProductType)
	if !categorySet[f.ProductType] {
		return fieldErr("form.product_type", "must be one of the listed categories")
	}
	fashion := fashionSet[f.ProductType]
	switch {
	case f.PresentationType == "" && fashion:
		return fieldErr("form.presentation_type", "is required for fashion")
	case f.PresentationType == "":
		f.PresentationType = "team_choice"
	case !presentationSet[f.PresentationType]:
		return fieldErr("form.presentation_type", "is not an allowed choice")
	case fashionOnlySet[f.PresentationType] && !fashion:
		return fieldErr("form.presentation_type", "is only for the fashion category")
	}
	if !photoPurposes[f.Purpose] {
		return fieldErr("form.purpose", "must be one of "+codeList(photoPurposes))
	}
	// D5.4 placement and aspect ratio.
	rows := placementMatrix[f.Purpose][orderType]
	if f.Purpose == "shopee" || f.Purpose == "tiktok" {
		f.Placement = "listing"
	}
	if f.Placement == "" {
		f.Placement = rows[0].Placement
	}
	def := ""
	for _, r := range rows {
		if r.Placement == f.Placement {
			def = r.AspectRatio
		}
	}
	if def == "" {
		return fieldErr("form.placement", "is not allowed for this purpose")
	}
	if f.AspectRatio = strings.TrimSpace(f.AspectRatio); f.AspectRatio == "" {
		f.AspectRatio = def
	} else if !aspectOK(f.AspectRatio) {
		return fieldErr("form.aspect_ratio", "must be W:H between 1:3 and 3:1")
	}
	// Style preset default, then dual-write into the v1 codes.
	if f.StylePreset == "" {
		f.StylePreset = "team_choice"
		if !video && (f.Purpose == "shopee" || f.Purpose == "tiktok") && (f.ImageRole == "" || f.ImageRole == "cover") {
			f.StylePreset = "white_clean"
		}
	}
	if !stylePresetSet[f.StylePreset] {
		return fieldErr("form.style_preset", "is not an allowed choice")
	}
	d := styleDerived[f.StylePreset]
	f.Background, f.Lighting, f.Tone, f.ModelType = d[0], d[1], d[2], modelDerived[f.PresentationType]
	// Brief extras.
	if err := multiOf("form.avoid_options", &f.AvoidOptions, avoidChoices); err != nil {
		return err
	}
	if !contains([]string{"hands", "model_female", "model_male"}, f.PresentationType) {
		kept := []string{}
		for _, a := range f.AvoidOptions {
			if a != "retouch_skin" {
				kept = append(kept, a)
			}
		}
		if f.AvoidOptions = kept; len(kept) == 0 {
			f.AvoidOptions = nil
		}
	}
	if err := validateURLs(f.ReferenceURLs); err != nil {
		return err
	}
	if len(f.ReferenceURLs) == 0 {
		f.ReferenceURLs = nil
	}
	if err := choiceOf("form.overlay_position", f.OverlayPosition, overlayPlaces); err != nil {
		return err
	}
	if f.OverlayText == "" {
		f.OverlayPosition = "" // D5.7
	} else if f.OverlayPosition == "" {
		f.OverlayPosition = "ai_choose"
	}
	defaulted(&f.LogoMode, "keep_on_product")
	if err := choiceOf("form.logo_mode", f.LogoMode, logoModes); err != nil {
		return err
	}
	if f.LogoMode == "add_logo" {
		if f.LogoFileID == "" {
			return fieldErr("form.logo_file_id", "is required when the logo is added")
		}
	} else {
		f.LogoFileID = ""
	}
	if f.MinInputSidePx != nil && (*f.MinInputSidePx < 1 || *f.MinInputSidePx > 20000) {
		return fieldErr("form.min_input_side_px", "must be between 1 and 20000")
	}
	if video {
		if err := f.validateVideo(); err != nil {
			return err
		}
		f.ImageRole, f.MixAllocation = "", nil
	} else {
		if err := f.validatePhoto(quantity); err != nil {
			return err
		}
		f.clearVideo()
	}
	if err := f.validateFiles(fileIDs); err != nil {
		return err
	}
	f.RiskFlags = f.riskFlags(video, fashion)
	f.FormVersion = FormVersion2
	return nil
}

func (f *formV2) validatePhoto(quantity int) error {
	defaulted(&f.ImageRole, "cover")
	if !imageRoleV2Set[f.ImageRole] {
		return fieldErr("form.image_role", "is not an allowed choice")
	}
	if f.ImageRole != "mixed" {
		f.MixAllocation = nil
		return nil
	}
	m := f.MixAllocation
	if m == nil {
		return fieldErr("form.mix_allocation", "is required for a mixed set")
	}
	if m.Cover < 0 || m.Detail < 0 || m.Lifestyle < 0 || m.Cover+m.Detail+m.Lifestyle != quantity {
		return fieldErr("form.mix_allocation", "must be non-negative and add up to the quantity")
	}
	n := 0
	for _, c := range []int{m.Cover, m.Detail, m.Lifestyle} {
		if c > 0 {
			n++
		}
	}
	if n < 2 {
		return fieldErr("form.mix_allocation", "needs at least two kinds of photo")
	}
	return nil
}

func (f *formV2) clearVideo() {
	f.VideoType, f.OpeningStyle, f.OpeningScene, f.Pace, f.AudioMode, f.Music, f.Voice = "", "", "", "", "", "", ""
	f.ScriptMode, f.ScriptText, f.Subtitles, f.CTAType, f.CTA, f.ReferenceVideoFile = "", "", "", "", "", ""
}

func defaulted(v *string, def string) {
	if *v == "" {
		*v = def
	}
}

func (f *formV2) validateVideo() error {
	f.DurationSeconds = 15
	if r := []rune(f.SellingPoints); len(r) > 500 {
		f.KeyMessage = string(r[:500])
	} else {
		f.KeyMessage = f.SellingPoints
	}
	defaulted(&f.VideoType, "team_choice")
	defaulted(&f.OpeningStyle, "team_choice")
	defaulted(&f.Pace, "medium")
	defaulted(&f.AudioMode, "music_only")
	defaulted(&f.CTAType, "team_choice")
	for _, e := range []struct {
		name, v string
		allowed map[string]bool
	}{{"form.video_type", f.VideoType, videoTypeSet}, {"form.opening_style", f.OpeningStyle, openingSet}, {"form.pace", f.Pace, videoPaces},
		{"form.audio_mode", f.AudioMode, audioSet}, {"form.cta_type", f.CTAType, ctaTypeSet}, {"form.music", f.Music, videoMusic},
		{"form.voice", f.Voice, voiceV2Set}, {"form.script_mode", f.ScriptMode, scriptModeSet}, {"form.subtitles", f.Subtitles, onOff}} {
		if err := choiceOf(e.name, e.v, e.allowed); err != nil {
			return err
		}
	}
	hasMusic := f.AudioMode == "music_only" || f.AudioMode == "voiceover_music"
	hasVoice := f.AudioMode == "voiceover_music" || f.AudioMode == "voiceover_only"
	if hasMusic {
		defaulted(&f.Music, "ai_choose")
	} else {
		f.Music = ""
	}
	if hasVoice {
		defaulted(&f.Voice, "team_choice")
		defaulted(&f.ScriptMode, "team_writes")
		defaulted(&f.Subtitles, "on")
	} else {
		f.Voice, f.ScriptMode, f.Subtitles = "", "", ""
	}
	if f.ScriptMode == "customer_provides" {
		if n := len([]rune(f.ScriptText)); n < ScriptMin {
			return fieldErr("form.script_text", fmt.Sprintf("must be %d to %d characters", ScriptMin, ScriptMax))
		}
	} else {
		f.ScriptText = ""
	}
	if f.CTAType == "promo" || f.CTAType == "custom" {
		if f.CTA == "" {
			return fieldErr("form.cta", "is required for this call to action")
		}
	} else {
		f.CTA = ""
	}
	return nil
}

// validateFiles is D5.9: every id canonical and pairwise different, primary within the product photos, at most 3 references.
func (f *formV2) validateFiles(fileIDs []string) error {
	if len(f.ReferenceFileIDs) > 3 {
		return fieldErr("form.reference_file_ids", "at most 3 reference photos")
	}
	if len(f.ReferenceFileIDs) == 0 {
		f.ReferenceFileIDs = nil
	}
	seen := map[string]bool{}
	for _, id := range fileIDs {
		seen[id] = true
	}
	add := func(name, id string) error {
		if err := canonicalUUID("form."+name, id); err != nil {
			return err
		}
		if seen[id] {
			return fieldErr("form."+name, "uses a file that is already used in this order")
		}
		seen[id] = true
		return nil
	}
	for _, id := range f.ReferenceFileIDs {
		if err := add("reference_file_ids", id); err != nil {
			return err
		}
	}
	for _, s := range []struct{ name, id string }{{"logo_file_id", f.LogoFileID}, {"reference_video_file_id", f.ReferenceVideoFile}} {
		if s.id == "" {
			continue
		}
		if err := add(s.name, s.id); err != nil {
			return err
		}
	}
	if len(fileIDs) == 1 {
		f.PrimaryFileID = fileIDs[0]
	}
	if f.PrimaryFileID != "" && !contains(fileIDs, f.PrimaryFileID) {
		return fieldErr("form.primary_file_id", "must be one of the product photos")
	}
	return nil
}

// riskFlags are computed once, in the documented order, before the form is marshaled and hashed (D7).
func (f *formV2) riskFlags(video, fashion bool) []string {
	var out []string
	add := func(cond bool, code string) {
		if cond {
			out = append(out, code)
		}
	}
	add(video && f.VideoType == "demo", "demo_video")
	add(f.LogoMode == "add_logo", "add_logo")
	add(f.OverlayText != "", "overlay_text")
	add(fashion && (f.PresentationType == "model_female" || f.PresentationType == "model_male"), "fashion_on_model")
	add(f.MinInputSidePx != nil && *f.MinInputSidePx < 1000, "low_res_input")
	add(video && f.ReferenceVideoFile != "", "reference_video")
	add(video && f.ScriptMode == "customer_provides", "custom_script")
	return out
}

// UploadKind is what one kind of customer upload accepts.
type UploadKind struct {
	ContentTypes map[string]string `json:"content_types"`
	MaxBytes     int64             `json:"max_bytes"`
}

const (
	MaxLogoBytes           = 5 << 20
	MaxReferenceVideoBytes = 100 << 20
)

var ReferenceVideoContentTypes = map[string]string{"video/mp4": "mp4", "video/quicktime": "mov"}

// UploadKinds are the presign `kind`s (contract E). The kind is not stored: the form's *_file_id slots carry the role and the
// stored content_type is checked against the slot at submit.
var UploadKinds = map[string]UploadKind{
	"product":         {InputContentTypes, MaxInputBytes},
	"reference":       {InputContentTypes, MaxInputBytes},
	"logo":            {map[string]string{"image/png": "png"}, MaxLogoBytes},
	"reference_video": {ReferenceVideoContentTypes, MaxReferenceVideoBytes},
}

// AllInputContentTypes is every type a customer upload may have: product/reference/logo photos and the reference video.
var AllInputContentTypes = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp", "video/mp4": "mp4", "video/quicktime": "mov"}

// MediaFormConfig is what GET /config adds for the Web to mirror: the option lists, the placement matrix and the fashion list.
func MediaFormConfig() map[string]any {
	return map[string]any{
		"form_version": FormVersion2, "fashion_categories": FashionCategories, "categories": FormCategories,
		"aspect_defaults": placementMatrix, "units_per_item": map[string]int{MediaTypePhoto: 1, MediaTypeVideo: 1},
		"script_min_chars": ScriptMin, "script_max_chars": ScriptMax, "max_extra_inputs": MaxExtraInputs,
		"upload_kinds": UploadKinds,
		"options": map[string][]string{
			"presentation_type": append(append([]string{}, presentationBase...), presentationFashion...), "style_preset": StylePresets,
			"video_type": VideoTypes, "opening_style": OpeningStyles, "audio_mode": AudioModes, "cta_type": CTATypes, "voice": VoicesV2,
			"image_role": ImageRolesV2, "script_mode": ScriptModes,
		},
	}
}
