package tiktok

import "testing"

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
