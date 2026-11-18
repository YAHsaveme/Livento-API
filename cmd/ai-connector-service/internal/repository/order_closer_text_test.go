package repository

import (
	"strings"
	"testing"
)

func TestOrderCloserTextIsSingleSpacedBoundedAndNilWhenEmpty(t *testing.T) {
	if got := orderCloserText("  chốt A01\n\n  2\t"); got == nil || *got != "chốt A01 2" {
		t.Fatalf("whitespace must collapse to single spaces: %v", got)
	}
	if got := orderCloserText(" \n\t "); got != nil {
		t.Fatalf("blank text must be stored as NULL: %q", *got)
	}
	long := orderCloserText(strings.Repeat("Đ", 800))
	if long == nil || len([]rune(*long)) != orderCloserTextMax {
		t.Fatalf("text must be cut at %d runes, not bytes: %v", orderCloserTextMax, long)
	}
	if got := orderCloserText("chốt\xff A01"); got == nil || *got != "chốt A01" {
		t.Fatalf("invalid UTF-8 must be dropped so Postgres accepts the row: %v", got)
	}
}
