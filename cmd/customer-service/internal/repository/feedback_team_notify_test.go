package repository

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFeedbackExcerptShortUnchanged(t *testing.T) {
	if got := feedbackExcerpt("Góp ý ngắn 😊"); got != "Góp ý ngắn 😊" {
		t.Fatalf("short excerpt changed: %q", got)
	}
	exact := strings.Repeat("ệ", maxFeedbackExcerpt)
	if got := feedbackExcerpt(exact); utf8.RuneCountInString(got) != maxFeedbackExcerpt || strings.ContainsRune(got, '…') {
		t.Fatalf("exact-length excerpt must not be marked cut: %d runes", utf8.RuneCountInString(got))
	}
}

func TestFeedbackExcerptCutsOnRuneBoundaries(t *testing.T) {
	long := strings.Repeat("ệ", maxFeedbackExcerpt+50)
	got := feedbackExcerpt(long)
	runes := []rune(got)
	if len(runes) != maxFeedbackExcerpt+1 || runes[maxFeedbackExcerpt] != '…' || !utf8.ValidString(got) {
		t.Fatalf("bad cut: %d runes, valid=%v", utf8.RuneCountInString(got), utf8.ValidString(got))
	}
	if string(runes[:maxFeedbackExcerpt]) != strings.Repeat("ệ", maxFeedbackExcerpt) {
		t.Fatal("excerpt content changed before the cut")
	}
	// A mixed-script message must never be cut mid UTF-8 sequence.
	mixed := strings.Repeat("a😊b", 80) // 320 runes
	got = feedbackExcerpt(mixed)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != maxFeedbackExcerpt+1 {
		t.Fatalf("mixed cut invalid: %d runes, valid=%v", utf8.RuneCountInString(got), utf8.ValidString(got))
	}
}
