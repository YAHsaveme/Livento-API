package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestParseMediaFormBriefFields(t *testing.T) {
	full := `{"product_name":"Máy xay","product_type":"Đồ gia dụng","purpose":"ads","aspect_ratio":"4:5","image_role":"cover",
	"input_angles":["front","detail"],"selling_points":"Nhỏ gọn","colors_materials":"Nhựa Tritan kem","background":"white","lighting":"soft_natural",
	"tone":"pastel","model_type":"hands_only","overlay_text":"Giảm 28%","overlay_position":"top","logo_mode":"keep_on_product",
	"avoid_options":["wrong_color","cut_logo"],"reference_urls":["https://a.vn/x"]}`
	out, err := ParseMediaForm(MediaTypePhoto, []byte(full))
	if err != nil || !strings.Contains(string(out), `"image_role":"cover"`) || !strings.Contains(string(out), `"avoid_options":["wrong_color","cut_logo"]`) {
		t.Fatalf("full photo brief: %s %v", out, err)
	}
	// An old order without the new fields round-trips with none of them added.
	old, _ := ParseMediaForm(MediaTypePhoto, []byte(`{"product_name":"a","product_type":"b","purpose":"web","aspect_ratio":"1:1"}`))
	if strings.Contains(string(old), "image_role") || strings.Contains(string(old), "avoid_options") {
		t.Fatalf("old form must stay as is: %s", old)
	}
	video := `{"product_name":"a","key_message":"b","duration_seconds":30,"pace":"fast","music":"upbeat","voice":"female","subtitles":"on","opening_scene":"Cận cảnh","purpose":"tiktok","background":"indoor"}`
	if out, err := ParseMediaForm(MediaTypeVideo, []byte(video)); err != nil || !strings.Contains(string(out), `"duration_seconds":30`) {
		t.Fatalf("full video brief: %s %v", out, err)
	}
	base := `"product_name":"a","product_type":"b","purpose":"web","aspect_ratio":"1:1"`
	for name, extra := range map[string]string{
		"bad background": `"background":"space"`, "bad role": `"image_role":"x"`, "dup angle": `"input_angles":["front","front"]`,
		"bad avoid": `"avoid_options":["x"]`, "long points": `"selling_points":"` + strings.Repeat("x", 501) + `"`,
		"video-only field": `"duration_seconds":30`,
	} {
		if _, err := ParseMediaForm(MediaTypePhoto, []byte("{"+base+","+extra+"}")); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("photo %s: want ErrInvalidInput, got %v", name, err)
		}
	}
	for name, extra := range map[string]string{"bad duration": `"duration_seconds":7`, "bad pace": `"pace":"x"`, "bad subtitles": `"subtitles":"yes"`, "photo-only field": `"image_role":"cover"`} {
		if _, err := ParseMediaForm(MediaTypeVideo, []byte(`{"product_name":"a","key_message":"b",`+extra+`}`)); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("video %s: want ErrInvalidInput, got %v", name, err)
		}
	}
}

func TestMediaBriefReferenceURLsAndControlChars(t *testing.T) {
	base := `"product_name":"a","product_type":"b","purpose":"web","aspect_ratio":"1:1"`
	six := `["https://a.vn/1","https://a.vn/2","https://a.vn/3","https://a.vn/4","https://a.vn/5","https://a.vn/6"]`
	for name, urls := range map[string]string{
		"javascript": `["javascript:alert(1)"]`, "data": `["data:text/html,x"]`, "userinfo": `["https://u:p@a.vn/x"]`,
		"six links": six, "empty link": `[""]`, "empty host": `["https:///x"]`,
		"too long": `["https://a.vn/` + strings.Repeat("x", 500) + `"]`,
	} {
		if _, err := ParseMediaForm(MediaTypePhoto, []byte(`{`+base+`,"reference_urls":`+urls+`}`)); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("photo %s: want ErrInvalidInput, got %v", name, err)
		}
		if _, err := ParseMediaForm(MediaTypeVideo, []byte(`{"product_name":"a","key_message":"b","reference_urls":`+urls+`}`)); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("video %s: want ErrInvalidInput, got %v", name, err)
		}
	}
	if _, err := ParseMediaForm(MediaTypePhoto, []byte(`{`+base+`,"reference_urls":["https://a.vn/x","http://b.vn/y"]}`)); err != nil {
		t.Errorf("valid links rejected: %v", err)
	}
	for _, field := range []string{"selling_points", "colors_materials", "overlay_text"} {
		if _, err := ParseMediaForm(MediaTypePhoto, []byte(`{`+base+`,"`+field+`":"a\u0000b"}`)); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s control char: want ErrInvalidInput, got %v", field, err)
		}
	}
}

func TestPhotoPurposeErrorListsEveryCode(t *testing.T) {
	_, err := ParseMediaForm(MediaTypePhoto, []byte(`{"product_name":"a","product_type":"b","purpose":"x","aspect_ratio":"1:1"}`))
	if err == nil || !strings.Contains(err.Error(), "ads") {
		t.Fatalf("purpose error must list ads: %v", err)
	}
}
