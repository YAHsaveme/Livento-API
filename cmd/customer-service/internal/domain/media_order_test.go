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

func TestMediaPrices(t *testing.T) {
	if MediaCreditPerUnit(MediaTypePhoto) != 5 || MediaCreditPerUnit(MediaTypeVideo) != 49 || MediaCreditPerUnit("x") != 0 {
		t.Fatal("photo 5 credit, video 49 credit")
	}
}
