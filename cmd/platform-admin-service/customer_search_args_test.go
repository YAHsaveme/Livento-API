package main

import (
	"strings"
	"testing"
	"time"
)

// A blank or control-character search must never widen the directory query: it is treated as no search.
func TestCustomerSearchArgPacking(t *testing.T) {
	now := time.Now()
	for _, search := range []string{"", " ", "\t\n", "\x01", " \x01 ", "\x02", "\x00\x7f", "\u0085"} {
		if got := customerArgs(businessQuery{From: now, To: now, Search: search})[2]; got != "" {
			t.Fatalf("search %q packed as %q, want no search", search, got)
		}
	}
	got, _ := customerArgs(businessQuery{From: now, To: now, Search: "  Nguyen\x01\x02Van\x7f  "})[2].(string)
	name, email, ok := strings.Cut(got, "\x01")
	if !ok || strings.Contains(email, "\x01") || email != "NguyenVan" || name != "%nguyenvan%" {
		t.Fatalf("packed search %q", got)
	}
}
