package domain

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

const (
	idA = "11111111-1111-4111-8111-111111111111"
	idB = "22222222-2222-4222-8222-222222222222"
	idC = "33333333-3333-4333-8333-333333333333"
	idD = "44444444-4444-4444-8444-444444444444"
)

// v2 builds a v2 form from the base fields plus extra JSON members.
func v2(extra string) json.RawMessage {
	base := `"form_version":2,"rights_confirmed":true,"product_name":"Áo thun","product_type":"Khác","selling_points":"Mềm mát","colors_materials":"Cotton đỏ","purpose":"shopee"`
	if extra != "" {
		base += "," + extra
	}
	return json.RawMessage("{" + base + "}")
}

func parseV2(t *testing.T, typ, extra string, qty int, ids ...string) map[string]any {
	t.Helper()
	if ids == nil {
		ids = []string{idA}
	}
	out, err := ParseMediaFormFor(typ, v2(extra), qty, ids)
	if err != nil {
		t.Fatalf("%s %s: %v", typ, extra, err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func rejectV2(t *testing.T, typ, extra string, qty int, wantField string, ids ...string) {
	t.Helper()
	if ids == nil {
		ids = []string{idA}
	}
	_, err := ParseMediaFormFor(typ, v2(extra), qty, ids)
	var fe *FieldError
	if !errors.As(err, &fe) || !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("%s %q: want a field error, got %v", typ, extra, err)
	}
	if wantField != "" && fe.Field != wantField {
		t.Fatalf("%s %q: field %q, want %q (%v)", typ, extra, fe.Field, wantField, err)
	}
}

func TestFormV1StaysByteForByte(t *testing.T) {
	const old = `{"product_name":"Áo","product_type":"b","purpose":"web","aspect_ratio":"1:1"}`
	const want = `{"product_name":"Áo","product_type":"b","purpose":"web","aspect_ratio":"1:1","style_notes":"","must_keep_notes":"","must_avoid_notes":""}`
	out, err := ParseMediaForm(MediaTypePhoto, []byte(old))
	if err != nil || string(out) != want {
		t.Fatalf("v1 photo changed: %s %v", out, err)
	}
	// Round trip: the stored form parses to itself.
	if again, err := ParseMediaForm(MediaTypePhoto, out); err != nil || string(again) != want {
		t.Fatalf("round trip: %s %v", again, err)
	}
	// An explicit version 1 is stored; absent writes no key.
	out, err = ParseMediaForm(MediaTypePhoto, []byte(`{"form_version":1,"product_name":"Áo","product_type":"b","purpose":"web","aspect_ratio":"1:1"}`))
	if err != nil || !strings.Contains(string(out), `"form_version":1`) {
		t.Fatalf("explicit v1: %s %v", out, err)
	}
	// A v1 form still takes the old keys and old limits, and refuses every v2-only key.
	if _, err = ParseMediaForm(MediaTypePhoto, []byte(`{"product_name":"a","product_type":"b","purpose":"web","aspect_ratio":"1:1","must_keep_notes":"x","input_angles":["front"],"overlay_text":"`+strings.Repeat("a", 300)+`"}`)); err != nil {
		t.Fatalf("v1 limits changed: %v", err)
	}
	for _, k := range []string{`"rights_confirmed":true`, `"style_preset":"white_clean"`, `"placement":"listing"`, `"customer_notes":"x"`, `"mix_allocation":{"cover":1}`} {
		if _, err := ParseMediaForm(MediaTypePhoto, []byte(`{"product_name":"a","product_type":"b","purpose":"web","aspect_ratio":"1:1",`+k+`}`)); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("v1 accepted v2-only key %s", k)
		}
	}
	for _, bad := range []string{`{"form_version":3}`, `{"form_version":"2"}`, `{"form_version":0}`, `{"form_version":null}`} {
		if _, err := ParseMediaForm(MediaTypePhoto, []byte(bad)); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("form_version %s must be refused", bad)
		}
	}
	if MaxPhotoQuantity != 10 || MaxVideoQuantity != 10 {
		t.Fatal("app cap is 10")
	}
}

func TestFormV2PhotoDefaultsAndDualWrite(t *testing.T) {
	m := parseV2(t, MediaTypePhoto, "", 1)
	for k, want := range map[string]any{"form_version": float64(2), "rights_confirmed": true, "placement": "listing", "aspect_ratio": "1:1",
		"presentation_type": "team_choice", "style_preset": "white_clean", "image_role": "cover", "logo_mode": "keep_on_product",
		"background": "white", "lighting": "bright_studio", "tone": "bright_fresh", "model_type": "ai_choose", "primary_file_id": idA} {
		if m[k] != want {
			t.Errorf("%s = %v, want %v", k, m[k], want)
		}
	}
	if _, ok := m["risk_flags"]; ok {
		t.Error("no flags expected")
	}
	// Not a marketplace: no white default. facebook picks feed 4:5; story gives 9:16.
	m = parseV2(t, MediaTypePhoto, `"purpose":"facebook","placement":"story"`, 1)
	if m["style_preset"] != "team_choice" || m["aspect_ratio"] != "9:16" || m["placement"] != "story" {
		t.Errorf("facebook story: %v", m)
	}
	// shopee forces listing, whatever the client sent; a chosen ratio is kept.
	m = parseV2(t, MediaTypePhoto, `"placement":"banner","aspect_ratio":"3:4"`, 1)
	if m["placement"] != "listing" || m["aspect_ratio"] != "3:4" {
		t.Errorf("shopee: %v", m)
	}
	m = parseV2(t, MediaTypePhoto, `"style_preset":"luxury_dark","presentation_type":"hands"`, 1)
	if m["background"] != "luxury" || m["tone"] != "dark_luxury" || m["model_type"] != "hands_only" {
		t.Errorf("dual write: %v", m)
	}
}

func TestFormV2VideoServerOwnedFields(t *testing.T) {
	m := parseV2(t, MediaTypeVideo, `"duration_seconds":60,"video_type":"demo"`, 2)
	if m["duration_seconds"] != float64(15) || m["key_message"] != "Mềm mát" || m["aspect_ratio"] != "9:16" || m["audio_mode"] != "music_only" || m["music"] != "ai_choose" {
		t.Errorf("video defaults: %v", m)
	}
	for _, k := range []string{"voice", "script_mode", "subtitles", "image_role", "mix_allocation"} {
		if _, ok := m[k]; ok {
			t.Errorf("%s must be dropped for music_only", k)
		}
	}
	long := strings.Repeat("ê", 450)
	m = parseV2(t, MediaTypeVideo, `"selling_points":"`+long+long[:100]+`"`, 1)
	if got := []rune(m["key_message"].(string)); len(got) != 500 {
		t.Errorf("key_message cut to %d", len(got))
	}
	m = parseV2(t, MediaTypeVideo, `"audio_mode":"voiceover_only","script_mode":"customer_provides","script_text":"`+strings.Repeat("a", 20)+`","music":"calm"`, 1)
	if m["voice"] != "team_choice" || m["subtitles"] != "on" || m["script_text"] == nil {
		t.Errorf("voiceover: %v", m)
	}
	if _, ok := m["music"]; ok {
		t.Error("music hidden for voiceover_only")
	}
	// A photo-only field on a video and the reverse are dropped, not errors.
	m = parseV2(t, MediaTypeVideo, `"image_role":"detail","mix_allocation":{"cover":1,"detail":0,"lifestyle":0}`, 1)
	if _, ok := m["image_role"]; ok {
		t.Error("image_role kept on video")
	}
	m = parseV2(t, MediaTypePhoto, `"video_type":"demo","audio_mode":"silent","cta_type":"promo","cta":"x","duration_seconds":30`, 1)
	for _, k := range []string{"video_type", "audio_mode", "cta_type", "cta", "duration_seconds", "key_message"} {
		if _, ok := m[k]; ok {
			t.Errorf("%s kept on photo", k)
		}
	}
}

func TestFormV2RiskFlagsGolden(t *testing.T) {
	cases := []struct {
		typ, extra string
		want       []string
	}{
		{MediaTypeVideo, `"video_type":"demo","presentation_type":"product_only"`, []string{"demo_video"}},
		{MediaTypePhoto, `"product_type":"Thời trang","presentation_type":"model_female","min_input_side_px":900,"overlay_text":"Sale"`, []string{"overlay_text", "fashion_on_model", "low_res_input"}},
		{MediaTypeVideo, `"logo_mode":"add_logo","logo_file_id":"` + idB + `","audio_mode":"voiceover_music","script_mode":"customer_provides","script_text":"` + strings.Repeat("x", 30) + `"`, []string{"add_logo", "custom_script"}},
		{MediaTypeVideo, `"reference_video_file_id":"` + idC + `","min_input_side_px":1000`, []string{"reference_video"}},
		{MediaTypePhoto, `"product_type":"Khác","presentation_type":"model_male"`, nil},
	}
	for _, c := range cases {
		m := parseV2(t, c.typ, c.extra, 1)
		if got := strings.Join(strs(m["risk_flags"]), ","); got != strings.Join(c.want, ",") {
			t.Errorf("%s: flags %q, want %v", c.extra, got, c.want)
		}
	}
	// A client-sent risk_flags is overwritten, and the same input always gives the same bytes (idempotency hash).
	a, _ := ParseMediaFormFor(MediaTypePhoto, v2(`"risk_flags":["demo_video"],"overlay_text":"Hi"`), 1, []string{idA})
	b, _ := ParseMediaFormFor(MediaTypePhoto, v2(`"overlay_text":"Hi"`), 1, []string{idA})
	if string(a) != string(b) || !strings.Contains(string(a), `"risk_flags":["overlay_text"]`) {
		t.Errorf("flags not deterministic: %s | %s", a, b)
	}
}

func TestFormV2CrossValidation(t *testing.T) {
	fashion := `"product_type":"Thời trang"`
	for _, c := range []struct {
		name, typ, extra, field string
		qty                     int
		ids                     []string
	}{
		{"rights not confirmed", "photo", `"rights_confirmed":false`, "form.rights_confirmed", 1, nil},
		{"unknown category label", "photo", `"product_type":"fashion"`, "form.product_type", 1, nil},
		{"fashion needs presentation", "photo", fashion, "form.presentation_type", 1, nil},
		{"mannequin outside fashion", "photo", `"presentation_type":"mannequin"`, "form.presentation_type", 1, nil},
		{"unknown presentation", "photo", `"presentation_type":"alien"`, "form.presentation_type", 1, nil},
		{"purpose", "photo", `"purpose":"lazada"`, "form.purpose", 1, nil},
		{"placement not in purpose", "photo", `"purpose":"web","placement":"story"`, "form.placement", 1, nil},
		{"video placement", "video", `"purpose":"facebook","placement":"banner"`, "form.placement", 1, nil},
		{"ratio too wide", "photo", `"aspect_ratio":"4:1"`, "form.aspect_ratio", 1, nil},
		{"ratio junk", "photo", `"aspect_ratio":"wide"`, "form.aspect_ratio", 1, nil},
		{"selling points too short", "photo", `"selling_points":"abcd"`, "form.selling_points", 1, nil},
		{"overlay too long", "photo", `"overlay_text":"` + strings.Repeat("a", 121) + `"`, "form.overlay_text", 1, nil},
		{"style preset", "photo", `"style_preset":"neon"`, "form.style_preset", 1, nil},
		{"mixed without allocation", "photo", `"image_role":"mixed"`, "form.mix_allocation", 2, nil},
		{"mixed wrong sum", "photo", `"image_role":"mixed","mix_allocation":{"cover":1,"detail":1,"lifestyle":0}`, "form.mix_allocation", 3, nil},
		{"mixed one kind only", "photo", `"image_role":"mixed","mix_allocation":{"cover":2,"detail":0,"lifestyle":0}`, "form.mix_allocation", 2, nil},
		{"mixed quantity 1", "photo", `"image_role":"mixed","mix_allocation":{"cover":1,"detail":0,"lifestyle":0}`, "form.mix_allocation", 1, nil},
		{"mixed negative", "photo", `"image_role":"mixed","mix_allocation":{"cover":3,"detail":-1,"lifestyle":0}`, "form.mix_allocation", 2, nil},
		{"mixed odd key", "photo", `"image_role":"mixed","mix_allocation":{"cover":1,"banner":1}`, "form", 2, nil},
		{"logo without file", "photo", `"logo_mode":"add_logo"`, "form.logo_file_id", 1, nil},
		{"logo file not a uuid", "photo", `"logo_mode":"add_logo","logo_file_id":"x"`, "form.logo_file_id", 1, nil},
		{"logo reuses a product file", "photo", `"logo_mode":"add_logo","logo_file_id":"` + idA + `"`, "form.logo_file_id", 1, nil},
		{"reference reuses logo", "photo", `"logo_mode":"add_logo","logo_file_id":"` + idB + `","reference_file_ids":["` + idB + `"]`, "form.logo_file_id", 1, nil},
		{"four references", "photo", `"reference_file_ids":["` + idB + `","` + idC + `","` + idD + `","55555555-5555-4555-8555-555555555555"]`, "form.reference_file_ids", 1, nil},
		{"primary not among files", "photo", `"primary_file_id":"` + idB + `"`, "form.primary_file_id", 1, []string{idA, idC}},
		{"overlay position bad", "photo", `"overlay_text":"x","overlay_position":"left"`, "form.overlay_position", 1, nil},
		{"min side zero", "photo", `"min_input_side_px":0`, "form.min_input_side_px", 1, nil},
		{"avoid unknown", "photo", `"avoid_options":["nope"]`, "form.avoid_options", 1, nil},
		{"video type", "video", `"video_type":"viral"`, "form.video_type", 1, nil},
		{"customer script too short", "video", `"audio_mode":"voiceover_only","script_mode":"customer_provides","script_text":"ngắn"`, "form.script_text", 1, nil},
		{"customer script too long", "video", `"audio_mode":"voiceover_only","script_mode":"customer_provides","script_text":"` + strings.Repeat("a", 251) + `"`, "form.script_text", 1, nil},
		{"promo without text", "video", `"cta_type":"promo"`, "form.cta", 1, nil},
		{"cta too long", "video", `"cta_type":"custom","cta":"` + strings.Repeat("a", 101) + `"`, "form.cta", 1, nil},
		{"voice", "video", `"audio_mode":"voiceover_only","voice":"robot"`, "form.voice", 1, nil},
		// Retired v1 keys and server-owned keys are refused when filled.
		{"must_keep_notes", "photo", `"must_keep_notes":"x"`, "form.must_keep_notes", 1, nil},
		{"must_avoid_notes", "photo", `"must_avoid_notes":"x"`, "form.must_avoid_notes", 1, nil},
		{"voiceover_or_text", "video", `"voiceover_or_text":"x"`, "form.voiceover_or_text", 1, nil},
		{"input_angles", "photo", `"input_angles":["front"]`, "form.input_angles", 1, nil},
		{"key_message", "video", `"key_message":"x"`, "form.key_message", 1, nil},
		{"background", "photo", `"background":"white"`, "form.background", 1, nil},
		{"model_type", "photo", `"model_type":"male"`, "form.model_type", 1, nil},
		{"unknown key", "photo", `"nonsense":1`, "form", 1, nil},
	} {
		t.Run(c.name, func(t *testing.T) { rejectV2(t, c.typ, c.extra, c.qty, c.field, c.ids...) })
	}
	rejectV2(t, "audio", ``, 1, "order_type")
}

func TestFormV2AcceptedBranches(t *testing.T) {
	// Fashion: all three fashion presentations, on-model gets the flag.
	for _, p := range []string{"mannequin", "flat_lay", "hanger", "model_female", "product_only"} {
		m := parseV2(t, MediaTypePhoto, `"product_type":"Thời trang","presentation_type":"`+p+`"`, 1)
		if m["presentation_type"] != p {
			t.Errorf("%s lost", p)
		}
	}
	// retouch_skin is dropped when no person is shown, kept when one is.
	if m := parseV2(t, MediaTypePhoto, `"avoid_options":["retouch_skin","add_props"]`, 1); strings.Join(strs(m["avoid_options"]), ",") != "add_props" {
		t.Errorf("retouch_skin kept: %v", m["avoid_options"])
	}
	if m := parseV2(t, MediaTypePhoto, `"presentation_type":"hands","avoid_options":["retouch_skin"]`, 1); strings.Join(strs(m["avoid_options"]), ",") != "retouch_skin" {
		t.Errorf("retouch_skin lost: %v", m["avoid_options"])
	}
	if m := parseV2(t, MediaTypePhoto, `"avoid_options":["retouch_skin"]`, 1); m["avoid_options"] != nil {
		t.Errorf("empty list must vanish: %v", m["avoid_options"])
	}
	// Mixed set, exact sum with two kinds.
	m := parseV2(t, MediaTypePhoto, `"image_role":"mixed","mix_allocation":{"cover":2,"detail":1,"lifestyle":0}`, 3)
	if m["mix_allocation"] == nil {
		t.Error("allocation lost")
	}
	// Not mixed: allocation dropped. Overlay position nulled without text, defaulted with text.
	m = parseV2(t, MediaTypePhoto, `"image_role":"detail","mix_allocation":{"cover":1},"overlay_position":"top"`, 1)
	if m["mix_allocation"] != nil || m["overlay_position"] != nil {
		t.Errorf("hidden fields kept: %v", m)
	}
	if m = parseV2(t, MediaTypePhoto, `"overlay_text":"Sale 50%"`, 1); m["overlay_position"] != "ai_choose" {
		t.Errorf("overlay default: %v", m["overlay_position"])
	}
	// add_logo with a file; keep_on_product drops a stray logo id.
	if m = parseV2(t, MediaTypePhoto, `"logo_mode":"add_logo","logo_file_id":"`+idB+`"`, 1); m["logo_file_id"] != idB {
		t.Errorf("logo: %v", m)
	}
	if m = parseV2(t, MediaTypePhoto, `"logo_file_id":"`+idB+`"`, 1); m["logo_file_id"] != nil {
		t.Errorf("stray logo kept: %v", m)
	}
	// Several product photos: no primary unless chosen; chosen one must belong.
	if m = parseV2(t, MediaTypePhoto, ``, 1, idA, idC); m["primary_file_id"] != nil {
		t.Errorf("primary invented: %v", m["primary_file_id"])
	}
	if m = parseV2(t, MediaTypePhoto, `"primary_file_id":"`+idC+`"`, 1, idA, idC); m["primary_file_id"] != idC {
		t.Errorf("primary: %v", m)
	}
	// A custom ratio at the 3:1 edge and a link pass; no side file is named.
	raw, err := ParseMediaFormFor(MediaTypeVideo, v2(`"aspect_ratio":"3:1","reference_urls":["https://a.vn/x"]`), 1, []string{idA})
	if err != nil || len(FormFileSlots(raw).IDs()) != 0 {
		t.Fatalf("edge ratio: %v", err)
	}
	// Side files are reported for sealing.
	raw, err = ParseMediaFormFor(MediaTypeVideo, v2(`"aspect_ratio":"3:1","reference_file_ids":["`+idB+`"],"reference_video_file_id":"`+idC+`","logo_mode":"add_logo","logo_file_id":"`+idD+`"`), 1, []string{idA})
	if err != nil {
		t.Fatal(err)
	}
	s := FormFileSlots(raw)
	if len(s.IDs()) != 3 || s.Logo != idD || s.Video != idC {
		t.Fatalf("slots: %+v", s)
	}
	if !s.SlotAccepts(idD, "image/png") || s.SlotAccepts(idD, "image/jpeg") || !s.SlotAccepts(idC, "video/quicktime") || s.SlotAccepts(idC, "image/png") ||
		!s.SlotAccepts(idB, "image/webp") || s.SlotAccepts(idB, "video/mp4") || s.SlotAccepts(idA, "video/mp4") {
		t.Fatal("slot content types")
	}
	if len(FormFileSlots(json.RawMessage(`{"product_name":"a"}`)).IDs()) != 0 {
		t.Fatal("v1 has no side files")
	}
}

func strs(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, x := range l {
		out = append(out, x.(string))
	}
	return out
}

func TestMediaFormConfigAndUploadKinds(t *testing.T) {
	c := MediaFormConfig()
	if c["form_version"] != 2 || c["fashion_categories"] == nil || c["aspect_defaults"] == nil || c["upload_kinds"] == nil {
		t.Fatalf("config: %v", c)
	}
	if _, err := json.Marshal(c); err != nil {
		t.Fatal(err)
	}
	if UploadKinds["logo"].MaxBytes != 5<<20 || UploadKinds["reference_video"].MaxBytes != 100<<20 || UploadKinds["product"].MaxBytes != MaxInputBytes {
		t.Fatal("kind limits")
	}
	// Every default placement of the matrix is accepted by the parser.
	for purpose, byType := range placementMatrix {
		for typ, rows := range byType {
			for _, r := range rows {
				m := parseV2(t, typ, `"purpose":"`+purpose+`","placement":"`+r.Placement+`"`, 1)
				if m["aspect_ratio"] != r.AspectRatio && purpose != "shopee" && purpose != "tiktok" {
					t.Errorf("%s/%s/%s ratio %v", purpose, typ, r.Placement, m["aspect_ratio"])
				}
			}
		}
	}
}

// The openapi MediaFormV2 schema must list exactly the keys formV2 decodes (a key missing there would be refused by clients
// that validate against the spec; an extra one would promise something the server refuses).
func TestOpenAPIMediaFormV2MatchesStruct(t *testing.T) {
	raw, err := os.ReadFile("../../../../docs/openapi/customer-media-orders.openapi.yaml")
	if err != nil {
		t.Skip("openapi file not reachable: ", err)
	}
	block := strings.ReplaceAll(string(raw), "\r\n", "\n")
	i := strings.Index(block, "\n    MediaFormV2:\n")
	j := strings.Index(block, "\n    ReplyRequest:")
	if i < 0 || j < i {
		t.Fatal("MediaFormV2 schema not found")
	}
	props := block[i:j]
	props = props[strings.Index(props, "\n      properties:\n"):]
	want := map[string]bool{}
	typ := reflect.TypeOf(formV2{})
	for k := 0; k < typ.NumField(); k++ {
		want[strings.Split(typ.Field(k).Tag.Get("json"), ",")[0]] = true
	}
	got := map[string]bool{}
	for _, line := range strings.Split(props, "\n") {
		if strings.HasPrefix(line, "        ") && !strings.HasPrefix(line, "         ") && strings.Contains(line, ":") {
			got[strings.TrimSpace(strings.SplitN(line, ":", 2)[0])] = true
		}
	}
	for k := range want {
		if !got[k] {
			t.Errorf("openapi MediaFormV2 lacks %q", k)
		}
	}
	for k := range got {
		if !want[k] {
			t.Errorf("openapi MediaFormV2 has %q the server does not decode", k)
		}
	}
}
