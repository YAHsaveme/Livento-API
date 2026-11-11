package notification

import (
	"fmt"
	"time"

	"github.com/livento/livento/pkg/emailkit"
)

// expiryKindLabel names a balance in the customer's words; it is a row label of the facts table, so it starts with a capital.
func expiryKindLabel(kind string) string {
	switch kind {
	case "photo":
		return "Lượt ảnh"
	case "video":
		return "Lượt video"
	default:
		return "Phút live"
	}
}

// renderWalletExpiring renders the reminder; payload["lots"] is a list of {kind, remaining, expires_at}.
func renderWalletExpiring(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	pairs := []string{}
	if lots, ok := payload["lots"].([]any); ok {
		for _, raw := range lots {
			lot, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			remaining, _ := number(lot, "remaining")
			pairs = append(pairs, expiryKindLabel(text(lot, "kind")),
				fmt.Sprintf("%s, hết hạn lúc %s", groupDigits(fmt.Sprintf("%d", remaining)), expiryTime(lot)))
		}
	}
	blocks := []emailkit.Block{emailkit.Paragraph("Một phần lượt trong gói của bạn sắp hết hạn trong 3 ngày tới. Hãy dùng trước khi hết hạn nhé:")}
	if len(pairs) > 0 {
		blocks = append(blocks, emailkit.Facts(pairs...))
	}
	return "[Livento] Lượt của bạn sắp hết hạn", emailkit.Message{
		Title: "Lượt của bạn sắp hết hạn", Preheader: "Dùng lượt ảnh, lượt video hoặc phút live trước khi hết hạn.",
		Blocks: blocks, Button: openStudio(brand, "Mở Studio"),
	}
}

func expiryTime(lot map[string]any) string {
	value := text(lot, "expires_at")
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed.In(vietnamLocation()).Format("15:04 ngày 02/01/2006")
	}
	return value
}
