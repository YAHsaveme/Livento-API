// Package notification renders and queues the system (transactional) email of Livento.
//
// Rendering is a pure function of a template name and its payload, so every message can be asserted
// without a database, a network or a clock.
package notification

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/emailkit"
)

// Render turns a queued message into its subject and HTML body. See RenderMessage.
func Render(template string, payload map[string]any) (subject string, body string, err error) {
	subject, body, _, err = RenderMessage(template, payload)
	return subject, body, err
}

// RenderMessage turns a queued message into its subject, its HTML body and the plain-text alternative. Every payload
// value is escaped by emailkit: a merchant name or a product title is attacker-influenced text and must never become
// markup. A value that could not be measured renders as domain.UnknownValue and never as 0, because 0 is a claim about
// the customer's own balance.
func RenderMessage(template string, payload map[string]any) (subject, body, plain string, err error) {
	var msg emailkit.Message
	brand := emailkit.BrandFromEnv()
	switch template {
	case domain.TemplatePaymentReceived:
		subject, msg = renderPaymentReceived(payload, brand)
	case domain.TemplateCreditGranted:
		subject, msg = renderCreditGranted(payload, brand)
	case domain.TemplateBalanceLow:
		subject, msg = renderBalanceLow(payload, brand)
	case domain.TemplateCreditExhausted:
		subject, msg = renderCreditExhausted(payload, brand)
	case domain.TemplateSessionEnded:
		subject, msg = renderSessionEnded(payload, brand)
	default:
		return "", "", "", fmt.Errorf("%w: %q", domain.ErrUnknownTemplate, template)
	}
	body, plain = msg.Render(brand)
	return cleanSubject(subject), body, plain, nil
}

// cleanSubject keeps a subject on one line (a payload value must never inject a header) and of a sane length.
func cleanSubject(subject string) string {
	subject = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, subject)), " ")
	if runes := []rune(subject); len(runes) > 120 {
		subject = string(runes[:119]) + "…"
	}
	return subject
}

// safeLabel admits a value into a subject line only when it looks like a plan name (letters in any script, digits, space,
// dot, dash, underscore; at most 40 characters). Anything else is left out of the subject; the body still shows it, escaped.
func safeLabel(value string) bool {
	if value == "" || len([]rune(value)) > 40 {
		return false
	}
	for _, r := range value {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == ' ', r == '.', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// known reports whether a rendered payload value is real data rather than the unknown marker.
func known(value string) bool { return value != domain.UnknownValue }

func openStudio(brand emailkit.Brand, label string) *emailkit.Button {
	return &emailkit.Button{Label: label, URL: brand.StudioURL()}
}

func renderPaymentReceived(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	plan := text(payload, "plan_name")
	amount := money(payload, "amount_vnd")
	topup := text(payload, "product_kind") == "topup"
	subject := "[Livento] Đã nhận thanh toán"
	if known(plan) && safeLabel(plan) {
		if topup {
			subject += ": " + plan
		} else {
			subject += " gói " + plan
		}
	}
	productLabel, closing := "Gói", "Nếu gói của bạn có kèm credit live, bạn sẽ nhận thêm một email xác nhận khi credit được cộng vào tài khoản."
	if topup {
		productLabel, closing = "Sản phẩm", "Số phút bạn vừa nạp sẽ được cộng vào tài khoản trong ít phút, bạn sẽ nhận thêm một email xác nhận. Gói đang dùng của bạn không thay đổi."
	}
	return subject, emailkit.Message{
		Title:     "Đã nhận thanh toán",
		Preheader: "Cảm ơn bạn đã tin dùng Livento. " + plan + ", " + amount + ".",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Cảm ơn bạn đã tin dùng Livento. Chúng tôi đã nhận được thanh toán của bạn."),
			emailkit.Facts(
				productLabel, plan,
				"Số tiền", amount,
				"Mã đơn", text(payload, "order_code"),
				"Thời điểm", timeText(payload, "paid_at"),
			),
			emailkit.Paragraph(closing),
		},
		Button: openStudio(brand, "Mở Studio"),
		Note:   "Không phải bạn thực hiện thanh toán này? Hãy gọi cho chúng tôi theo số điện thoại ở cuối email.",
	}
}

func renderCreditGranted(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	minutes := duration(payload, "credit_grant_ms", "credit_minutes")
	balance := duration(payload, "balance_ms", "balance_minutes")
	subject := "[Livento] Đã cộng credit vào tài khoản"
	if known(minutes) {
		subject = "[Livento] Đã cộng " + minutes + " credit vào tài khoản"
	}
	return subject, emailkit.Message{
		Title:     "Credit đã được cộng",
		Preheader: "Tài khoản Livento của bạn vừa được cộng thêm credit live.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Tài khoản Livento của bạn vừa được cộng thêm credit live. Bạn có thể dùng ngay cho phiên live tiếp theo."),
			emailkit.Facts(
				"Credit được cộng", minutes,
				"Số dư hiện tại", balance,
				"Thời điểm", timeText(payload, "granted_at"),
			),
			emailkit.Callout("Credit không có hạn sử dụng."),
		},
		Button: openStudio(brand, "Bắt đầu phiên live"),
	}
}

func renderBalanceLow(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	balance := duration(payload, "balance_ms", "balance_minutes")
	threshold := duration(payload, "threshold_ms", "threshold_minutes")
	subject := "[Livento] Credit sắp hết"
	if known(balance) {
		subject += ": còn " + balance
	}
	return subject, emailkit.Message{
		Title:     "Credit sắp hết",
		Preheader: "Số dư credit của bạn đang ở mức thấp.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Số dư credit của bạn đang ở mức thấp. Phiên live đang chạy có thể dừng khi credit về 0."),
			emailkit.Facts(
				"Số dư hiện tại", balance,
				"Ngưỡng cảnh báo", threshold,
			),
		},
		Button: openStudio(brand, "Nạp thêm credit"),
	}
}

func renderCreditExhausted(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	balance := duration(payload, "balance_ms", "balance_minutes")
	return "[Livento] Credit đã hết, nạp thêm để tiếp tục live", emailkit.Message{
		Title:     "Credit đã hết",
		Preheader: "Phiên live sẽ không chạy được cho đến khi bạn nạp thêm credit.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Tài khoản của bạn đã dùng hết credit. Phiên live sẽ không chạy được cho đến khi bạn nạp thêm."),
			emailkit.Facts("Số dư hiện tại", balance),
		},
		Button: openStudio(brand, "Nạp thêm credit"),
	}
}

func renderSessionEnded(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	return "[Livento] Phiên live đã kết thúc", emailkit.Message{
		Title:     "Phiên live đã kết thúc",
		Preheader: "Tóm tắt phiên live của bạn.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Phiên live của bạn đã kết thúc. Dưới đây là tóm tắt."),
			emailkit.Facts(
				"Thời lượng", duration(payload, "duration_ms", "duration_minutes"),
				"Lý do kết thúc", text(payload, "ended_reason"),
				"Credit tạm tính", duration(payload, "credit_used_ms", "credit_used_minutes"),
				"Thời điểm", timeText(payload, "ended_at"),
			),
			emailkit.Paragraph("Credit có thể thay đổi khi đối soát hoàn tất. Xem số liệu cập nhật trong lịch sử phiên tại Studio."),
		},
		Button: openStudio(brand, "Xem lại phiên live"),
	}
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
	return parsed.In(vietnamLocation()).Format("15:04 ngày 02/01/2006")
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
