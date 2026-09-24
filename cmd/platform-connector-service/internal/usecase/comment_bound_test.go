package usecase

import (
	"strings"
	"testing"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func TestCanonicalCommentCodePointBoundPreservesExactText(t *testing.T) {
	uc := NewIngestionUsecase(nil, nil, 0, 0)
	for _, text := range []string{"a", strings.Repeat("a", 499), strings.Repeat("a", 500), strings.Repeat("a", 501), strings.Repeat("a", 999), strings.Repeat("a", 1000), strings.Repeat("ắ", 1000), strings.Repeat("😀", 1000), strings.Repeat("a\u0301", 500), "a  b"} {
		got, err := uc.normalizeChat(domain.ChatMessageRequest{
			TenantID: "tenant-1", SessionID: "business-1", Platform: "facebook",
			PlatformMessageID: "message-1", UserID: "viewer-1", Message: text,
		})
		if err != nil || got.Message != text {
			t.Fatalf("length %d: text=%q error=%v", len([]rune(text)), got.Message, err)
		}
	}
	for _, text := range []string{"", "   ", strings.Repeat("a", 1001), strings.Repeat("ắ", 1001), strings.Repeat("😀", 1001), strings.Repeat("a\u0301", 500) + "a", string([]byte{0xff})} {
		_, err := uc.normalizeChat(domain.ChatMessageRequest{TenantID: "tenant-1", SessionID: "business-1", Message: text})
		if !IsValidationError(err) {
			t.Fatalf("invalid length %d: error = %v", len([]rune(text)), err)
		}
	}
}

func TestCanonicalCommentMarksGeneratedSourceIdentityAndTime(t *testing.T) {
	uc := NewIngestionUsecase(nil, nil, 0, 0)
	got, err := uc.normalizeChat(domain.ChatMessageRequest{TenantID: "tenant-1", SessionID: "business-1", Message: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Metadata["source_timestamp_generated"] != true || got.Metadata["source_message_id_generated"] != true {
		t.Fatalf("generated provenance markers missing: %#v", got.Metadata)
	}
}
