// Package notification renders and queues the system (transactional) email of Livento.
//
// Rendering is a pure function of a template name and its payload, so every message can be asserted
// without a database, a network or a clock.
package notification

import (
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// brandLink is the one place the studio address is written. The brief requires every system email to
// carry a link back to the product.
const brandLink = "https://studio.livento.id.vn/studio"

// footer is the closing line of every system email: these messages are one-way.
const footer = "Đây là email hệ thống của LIVENTO, vui lòng không trả lời."

// Render turns a queued message into its subject and HTML body. Every payload value passes through
// html.EscapeString: a merchant name or a product title is attacker-influenced text and must never
// become markup. A value that could not be measured renders as domain.UnknownValue and never as 0,
// because 0 is a claim about the customer's own balance.
func Render(template string, payload map[string]any) (subject string, body string, err error) {
	switch template {
	case domain.TemplatePaymentReceived:
		return renderPaymentReceived(payload)
	case domain.TemplateCreditGranted:
		return renderCreditGranted(payload)
	case domain.TemplateBalanceLow:
		return renderBalanceLow(payload)
	case domain.TemplateCreditExhausted:
		return renderCreditExhausted(payload)
	case domain.TemplateSessionEnded:
		return renderSessionEnded(payload)
	default:
		return "", "", fmt.Errorf("%w: %q", domain.ErrUnknownTemplate, template)
	}
}

func renderPaymentReceived(payload map[string]any) (string, string, error) {
	plan := text(payload, "plan_name")
	amount := money(payload, "amount_vnd")
	order := text(payload, "order_code")
	body := document("Đã nhận thanh toán",
		paragraph("LIVENTO đã nhận được thanh toán cho gói "+strong(plan)+"."),
		definitionList(
			"số tiền", amount,
			"mã đơn", order,
			"thời điểm", timeText(payload, "paid_at"),
		),
		paragraph(link("Mở Studio để xem gói và số dư credit của bạn →")),
	)
	return "LIVENTO — Đã nhận thanh toán", body, nil
}

func renderCreditGranted(payload map[string]any) (string, string, error) {
	minutes := duration(payload, "credit_grant_ms", "credit_minutes")
	balance := duration(payload, "balance_ms", "balance_minutes")
	body := document("Đã nạp credit vào tài khoản",
		paragraph("Tài khoản LIVENTO của bạn vừa được cộng thêm credit."),
		definitionList(
			"credit được cộng", minutes,
			"số dư hiện tại", balance,
			"thời điểm", timeText(payload, "granted_at"),
		),
		paragraph(link("Mở Studio để dùng credit cho phiên live tiếp theo →")),
	)
	return "LIVENTO — Đã nạp credit", body, nil
}

func renderBalanceLow(payload map[string]any) (string, string, error) {
	balance := duration(payload, "balance_ms", "balance_minutes")
	threshold := duration(payload, "threshold_ms", "threshold_minutes")
	body := document("Credit sắp hết",
		paragraph("Số dư credit của bạn đang ở mức thấp. Phiên live có thể dừng khi credit về 0."),
		definitionList(
			"số dư hiện tại", balance,
			"ngưỡng cảnh báo", threshold,
		),
		paragraph(link("Nạp thêm credit trong Studio →")),
	)
	return "LIVENTO — Credit sắp hết", body, nil
}

func renderCreditExhausted(payload map[string]any) (string, string, error) {
	balance := duration(payload, "balance_ms", "balance_minutes")
	body := document("Credit đã hết",
		paragraph("Tài khoản của bạn đã dùng hết credit. Phiên live sẽ không chạy được cho tới khi bạn nạp thêm."),
		definitionList("số dư hiện tại", balance),
		paragraph(link("Nạp thêm credit trong Studio →")),
	)
	return "LIVENTO — Credit đã hết", body, nil
}

func renderSessionEnded(payload map[string]any) (string, string, error) {
	body := document("Phiên live đã kết thúc",
		paragraph("Phiên live của bạn đã kết thúc."),
		definitionList(
			"thời lượng", duration(payload, "duration_ms", "duration_minutes"),
			"lý do kết thúc", text(payload, "ended_reason"),
			"credit đã dùng", duration(payload, "credit_used_ms", "credit_used_minutes"),
			"thời điểm", timeText(payload, "ended_at"),
		),
		paragraph(link("Xem lại phiên live trong Studio →")),
	)
	return "LIVENTO — Phiên live đã kết thúc", body, nil
}

// text reads a string payload field. A missing or blank field is not empty in the rendered message:
// it is the honest "chưa có dữ liệu".
func text(payload map[string]any, key string) string {
	value, ok := payload[key]
	if !ok || value == nil {
		return domain.UnknownValue
	}
	rendered := strings.TrimSpace(fmt.Sprint(value))
	if rendered == "" {
		return domain.UnknownValue
	}
	return rendered
}

// money renders a VND amount with thousands separators, or the unknown marker when it was never
// recorded. A missing amount must never appear as 0 đồng.
func money(payload map[string]any, key string) string {
	value, ok := number(payload, key)
	if !ok {
		return domain.UnknownValue
	}
	return groupDigits(fmt.Sprintf("%d", value)) + " ₫"
}

// duration renders durations as whole minutes. If the payload supplies a millisecond value
// (ending in _ms), it converts to whole minutes; if already in minutes (ending in _minutes), it is
// formatted directly without double-converting.
func duration(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := number(payload, key)
		if !ok {
			continue
		}
		minutes := value
		if strings.HasSuffix(key, "_ms") {
			minutes = value / 60000
		}
		return groupDigits(fmt.Sprintf("%d", minutes)) + " phút"
	}
	return domain.UnknownValue
}

func timeText(payload map[string]any, key string) string {
	value := text(payload, key)
	if value == domain.UnknownValue {
		return value
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return value // already a human string; passing it through is better than inventing a date
	}
	return parsed.In(vietnamLocation()).Format("15:04 ngày 02/01/2006 (MST)")
}

func vietnamLocation() *time.Location {
	location, err := time.LoadLocation("Asia/Ho_Chi_Minh")
	if err != nil {
		return time.FixedZone("+07", 7*60*60)
	}
	return location
}

func number(payload map[string]any, key string) (int64, bool) {
	value, ok := payload[key]
	if !ok || value == nil {
		return 0, false
	}
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case float64:
		return int64(typed), true
	case float32:
		return int64(typed), true
	default:
		return 0, false
	}
}

// groupDigits inserts the Vietnamese thousands separator (a dot).
func groupDigits(digits string) string {
	negative := strings.HasPrefix(digits, "-")
	if negative {
		digits = digits[1:]
	}
	var grouped strings.Builder
	for index, digit := range digits {
		if index > 0 && (len(digits)-index)%3 == 0 {
			grouped.WriteByte('.')
		}
		grouped.WriteRune(digit)
	}
	if negative {
		return "-" + grouped.String()
	}
	return grouped.String()
}

func document(title string, blocks ...string) string {
	return "<!doctype html><html lang=\"vi\"><head><meta charset=\"utf-8\">" +
		"<title>" + html.EscapeString(title) + "</title></head>" +
		"<body style=\"font-family:Arial,Helvetica,sans-serif;color:#1a1a2e;line-height:1.5\">" +
		"<h2 style=\"color:#0f6fbd\">LIVENTO</h2>" +
		"<h3>" + html.EscapeString(title) + "</h3>" +
		strings.Join(blocks, "") +
		"<hr><p style=\"font-size:12px;color:#666\">" + html.EscapeString(footer) + "</p>" +
		"</body></html>"
}

func paragraph(inner string) string { return "<p>" + inner + "</p>" }

// strong is only ever given already-escaped text.
func strong(value string) string { return "<strong>" + html.EscapeString(value) + "</strong>" }

// definitionList renders label/value pairs; both sides are escaped here.
func definitionList(pairs ...string) string {
	var list strings.Builder
	list.WriteString("<ul>")
	for index := 0; index+1 < len(pairs); index += 2 {
		list.WriteString("<li>" + html.EscapeString(pairs[index]) + ": " +
			html.EscapeString(pairs[index+1]) + "</li>")
	}
	list.WriteString("</ul>")
	return list.String()
}

func link(label string) string {
	return "<a href=\"" + html.EscapeString(brandLink) + "\">" + html.EscapeString(label) + "</a>"
}
