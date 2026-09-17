package tiktok

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateDirectVideoPostPullFromURL(t *testing.T) {
	req := DirectVideoPostRequest{
		PostInfo: DirectPostInfo{PrivacyLevel: PrivacySelfOnly},
		SourceInfo: VideoSourceInfo{
			Source:   SourcePullFromURL,
			VideoURL: "https://cdn.example.com/video.mp4",
		},
	}
	if err := validateDirectVideoPost(req); err != nil {
		t.Fatalf("validateDirectVideoPost() error = %v", err)
	}
}

func TestValidateDirectVideoPostRequiresFileUploadMetadata(t *testing.T) {
	req := DirectVideoPostRequest{
		PostInfo:   DirectPostInfo{PrivacyLevel: PrivacySelfOnly},
		SourceInfo: VideoSourceInfo{Source: SourceFileUpload},
	}
	if err := validateDirectVideoPost(req); err == nil {
		t.Fatal("validateDirectVideoPost() error = nil, want FILE_UPLOAD metadata error")
	}
}

func TestContentPostingRejectsNonSuccessHTTPWithSuccessShapedJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"data":{"publish_id":"must-not-use"},"error":{"code":"ok"}}`))
	}))
	defer server.Close()
	client := NewClient("key", "secret")
	client.BaseURL = server.URL
	client.HTTPClient = server.Client()
	result, err := client.FetchPostStatus(context.Background(), "token", "publish-1")
	if result != nil || err == nil || !strings.Contains(err.Error(), "HTTP 429") {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}
