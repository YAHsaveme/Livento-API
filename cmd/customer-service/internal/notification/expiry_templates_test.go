package notification

import (
	"strings"
	"testing"
)

func TestWalletExpiringRendersVietnameseWithoutCredit(t *testing.T) {
	payload := map[string]any{"lots": []any{
		map[string]any{"kind": "photo", "remaining": float64(4), "expires_at": "2026-11-11T02:00:00Z"},
		map[string]any{"kind": "video", "remaining": int64(1), "expires_at": "2026-11-12T02:00:00Z"},
		map[string]any{"kind": "live", "remaining": float64(30), "expires_at": "<b>x</b>"},
	}}
	subject, body, plain, err := RenderMessage("wallet_expiring", payload)
	if err != nil || plain == "" {
		t.Fatalf("render: %v", err)
	}
	for _, want := range []string{"lượt ảnh", "lượt video", "phút live", "Lượt ảnh", "Lượt video", "Phút live", "09:00 ngày 11/11/2026", "3 ngày"} {
		if !strings.Contains(body, want) {
			t.Errorf("body misses %q", want)
		}
	}
	if strings.Contains(strings.ToLower(subject+body+plain), "credit") {
		t.Error("the word credit must not reach the customer")
	}
	if strings.Contains(body, "<b>x</b>") {
		t.Error("payload text must be escaped")
	}
}
