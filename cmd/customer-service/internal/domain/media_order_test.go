package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestParseMediaFormValidatesPerTypeAndRejectsUnknownFields(t *testing.T) {
	good := `{"product_name":" Áo ","product_type":"fashion","purpose":"tiktok","aspect_ratio":"9:16"}`
	out, err := ParseMediaForm(MediaTypePhoto, []byte(good))
	if err != nil || !strings.Contains(string(out), `"product_name":"Áo"`) {
		t.Fatalf("valid photo form: %s %v", out, err)
	}
	video, err := ParseMediaForm(MediaTypeVideo, []byte(`{"product_name":"Áo","key_message":"Giảm 20%"}`))
	if err != nil || !strings.Contains(string(video), `"aspect_ratio":"9:16"`) {
		t.Fatalf("video aspect ratio defaults to 9:16: %s %v", video, err)
	}
	bad := map[string]string{
		"unknown field":   `{"product_name":"a","product_type":"b","purpose":"web","aspect_ratio":"1:1","extra":1}`,
		"missing name":    `{"product_type":"b","purpose":"web","aspect_ratio":"1:1"}`,
		"bad purpose":     `{"product_name":"a","product_type":"b","purpose":"zalo","aspect_ratio":"1:1"}`,
		"bad ratio":       `{"product_name":"a","product_type":"b","purpose":"web","aspect_ratio":"wide"}`,
		"long notes":      `{"product_name":"a","product_type":"b","purpose":"web","aspect_ratio":"1:1","style_notes":"` + strings.Repeat("x", 2001) + `"}`,
		"bad reference":   `{"product_name":"a","product_type":"b","purpose":"web","aspect_ratio":"1:1","reference_urls":["ftp://x"]}`,
		"trailing object": good + `{}`,
		"not an object":   `[]`,
	}
	for name, raw := range bad {
		if _, err := ParseMediaForm(MediaTypePhoto, []byte(raw)); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: want ErrInvalidInput, got %v", name, err)
		}
	}
	if _, err := ParseMediaForm(MediaTypeVideo, []byte(`{"product_name":"a"}`)); err == nil {
		t.Error("a video needs its key message")
	}
	if _, err := ParseMediaForm("audio", []byte(`{}`)); err == nil {
		t.Error("unknown order type")
	}
}

// An order of N photos charges N photo units and M videos charge M video units: the kind is the order type, nothing else.
func TestMediaUnitKindIsTheOrderType(t *testing.T) {
	if MediaUnitKind(MediaTypePhoto) != "photo" || MediaUnitKind(MediaTypeVideo) != "video" || MediaUnitKind("x") != "" {
		t.Fatal("photo orders charge photo units, video orders charge video units")
	}
	var short error = &InsufficientUnitsError{Kind: "video"}
	if !errors.Is(short, ErrUnitsInsufficient) || short.Error() != "not enough video units" {
		t.Fatalf("the error names the kind: %v", short)
	}
}
