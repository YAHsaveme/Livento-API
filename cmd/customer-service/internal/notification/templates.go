// Package notification renders and queues the system (transactional) email of Livento.
//
// Rendering is a pure function of a template name and its payload, so every message can be asserted
// without a database, a network or a clock.
package notification

import (
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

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
	case "payment_receipt", "refund_notice":
		subject, msg = renderReceipt(template, payload, brand)
	case domain.TemplateBalanceLow:
		subject, msg = renderBalanceLow(payload, brand)
	case domain.TemplateCreditExhausted:
		subject, msg = renderCreditExhausted(payload, brand)
	case domain.TemplateSessionEnded:
		subject, msg = renderSessionEnded(payload, brand)
	case domain.TemplateWalletExpiring:
		subject, msg = renderWalletExpiring(payload, brand)
	case "media_order_received", "media_order_needs_info", "media_order_delivered", "media_order_fix_decided":
		subject, msg = renderMediaOrder(template, payload, brand)
	case "media_team_new_order", "media_team_info_replied", "media_team_fix_requested":
		subject, msg = renderMediaTeam(template, payload, brand)
	case "feedback_team_new":
		subject, msg = renderFeedbackTeam(template, payload, brand)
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
	productLabel, closing := "Gói", "Nếu gói của bạn có kèm phút live, bạn sẽ nhận thêm một email xác nhận khi phút live được cộng vào tài khoản."
	if topup {
		productLabel, closing = "Sản phẩm", "Số phút live bạn vừa mua sẽ được cộng vào tài khoản trong ít phút, bạn sẽ nhận thêm một email xác nhận. Gói đang dùng của bạn không thay đổi."
	}
	return subject, emailkit.Message{
		Title:     "Đã nhận thanh toán",
		Preheader: "Cảm ơn bạn đã tin dùng Livento. Chúng tôi đã nhận được thanh toán của bạn.",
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

// renderReceipt is the e-mail that carries an issued receipt PDF (OC3 ADR-005). The PDF is the document; the e-mail only
// names it. Payload: receipt_id, receipt_number, kind, amount_vnd, effective_at, plan_name.
func renderReceipt(template string, payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	number := text(payload, "receipt_number")
	refund := template == "refund_notice"
	title, intro := "Biên nhận thanh toán", "Đính kèm là biên nhận thanh toán LIVENTO cho khoản thanh toán đã được xác minh của bạn."
	if refund {
		title, intro = "Thông báo hoàn tiền", "Đính kèm là thông báo hoàn tiền LIVENTO cho khoản hoàn tiền đã được xác minh."
	}
	subject := "[Livento] " + title
	if known(number) && safeLabel(number) {
		subject += " " + number
	}
	return subject, emailkit.Message{
		Title:     title,
		Preheader: intro,
		Blocks: []emailkit.Block{
			emailkit.Paragraph(intro),
			emailkit.Facts(
				"Số chứng từ", number,
				"Gói", text(payload, "plan_name"),
				"Số tiền", money(payload, "amount_vnd"),
				"Thời điểm giao dịch", timeText(payload, "effective_at"),
			),
			emailkit.Paragraph("Chứng từ do LIVENTO phát hành; không phải hóa đơn giá trị gia tăng/hóa đơn điện tử và không thay thế chứng từ ngân hàng. Bạn cũng có thể tải lại chứng từ trong mục Thanh toán của Studio."),
		},
		Button: openStudio(brand, "Mở Studio"),
		Note:   "Không phải bạn thực hiện giao dịch này? Hãy gọi cho chúng tôi theo số điện thoại ở cuối email.",
	}
}

func renderCreditGranted(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	minutes := duration(payload, "credit_grant_ms", "credit_minutes")
	photo, video := units(payload, "photo_units", ""), units(payload, "video_units", "")
	// What the plan added, in the customer's words: live minutes, plus photo and video units when the plan has them.
	// An unmeasured minute grant still gets its row (as unknown) unless the plan is units-only.
	granted, facts := []string{}, []string{}
	if known(minutes) || (photo == "" && video == "") {
		facts = append(facts, "Phút live được cộng", minutes, "Số dư phút live", duration(payload, "balance_ms", "balance_minutes"))
		if known(minutes) {
			granted = append(granted, minutes)
		}
	}
	// A balance that could not be read renders as unknown, never as 0.
	if photo != "" {
		granted = append(granted, photo+" lượt ảnh")
		facts = append(facts, "Lượt ảnh được cộng", photo, "Số dư lượt ảnh", units(payload, "photo_balance", domain.UnknownValue))
	}
	if video != "" {
		granted = append(granted, video+" lượt video")
		facts = append(facts, "Lượt video được cộng", video, "Số dư lượt video", units(payload, "video_balance", domain.UnknownValue))
	}
	facts = append(facts, "Thời điểm", timeText(payload, "granted_at"))
	subject := "[Livento] Đã cộng phút live vào tài khoản"
	if len(granted) > 0 {
		subject = "[Livento] Đã cộng " + strings.Join(granted, ", ") + " vào tài khoản"
	}
	return subject, emailkit.Message{
		Title:     "Đã cộng vào tài khoản",
		Preheader: "Tài khoản Livento của bạn vừa được cộng thêm số dư từ gói đã mua.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Tài khoản Livento của bạn vừa được cộng thêm số dư từ gói đã mua. Bạn có thể dùng ngay."),
			emailkit.Facts(facts...),
			emailkit.Callout("Số dư có hạn sử dụng theo từng gói; phần sắp hết hạn được dùng trước."),
		},
		Button: openStudio(brand, "Mở Studio"),
	}
}

// units renders a whole-number count (photo or video units), or fallback when the key is absent or negative.
func units(payload map[string]any, key, fallback string) string {
	if value, ok := number(payload, key); ok && value >= 0 {
		return groupDigits(fmt.Sprintf("%d", value))
	}
	return fallback
}

func renderBalanceLow(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	balance := duration(payload, "balance_ms", "balance_minutes")
	threshold := duration(payload, "threshold_ms", "threshold_minutes")
	subject := "[Livento] Phút live sắp hết"
	if known(balance) {
		subject += ": còn " + balance
	}
	return subject, emailkit.Message{
		Title:     "Phút live sắp hết",
		Preheader: "Số dư phút live của bạn đang ở mức thấp.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Số dư phút live của bạn đang ở mức thấp. Phiên live đang chạy có thể dừng khi phút live về 0."),
			emailkit.Facts(
				"Số dư hiện tại", balance,
				"Ngưỡng cảnh báo", threshold,
			),
		},
		Button: openStudio(brand, "Mua thêm phút live"),
	}
}

func renderCreditExhausted(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	balance := duration(payload, "balance_ms", "balance_minutes")
	return "[Livento] Đã hết phút live, mua thêm để tiếp tục live", emailkit.Message{
		Title:     "Đã hết phút live",
		Preheader: "Phiên live sẽ không chạy được cho đến khi bạn mua thêm phút live.",
		Blocks: []emailkit.Block{
			emailkit.Paragraph("Tài khoản của bạn đã dùng hết phút live. Phiên live sẽ không chạy được cho đến khi bạn mua thêm."),
			emailkit.Facts("Số dư hiện tại", balance),
		},
		Button: openStudio(brand, "Mua thêm phút live"),
	}
}

func renderSessionEnded(payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	outcome := text(payload, "outcome")
	title := domain.SessionOutcomeTitle(outcome)
	sentence, label, module := title+".", "Xem kết quả phiên", "analytics"
	failureLabel := text(payload, "failure_label")
	if !known(failureLabel) {
		failureLabel = publicFailure(nil)
	}
	switch outcome {
	case "failed_to_start":
		sentence = "Phiên chưa lên sóng. " + failureLabel
		label = "Kiểm tra và tạo lại"
	case "canceled":
		sentence = "Phiên đã được hủy trước khi lên sóng."
		label = "Kiểm tra và tạo lại"
	case "interrupted":
		sentence = "Phiên đang phát đã bị gián đoạn. " + failureLabel
		label = "Kiểm tra và tạo lại"
	case "credit_exhausted":
		label = "Mua thêm phút live"
		module = "usage"
	}
	session := text(payload, "session_title")
	if !known(session) {
		session = "Đang cập nhật"
	}
	if channel := text(payload, "channel_name"); known(channel) {
		session += " · " + channel
	}
	pending := func(s string) string {
		if !known(s) {
			return "Đang cập nhật"
		}
		return s
	}
	facts := []string{"Thời điểm", pending(timeText(payload, "ended_at")), "Thời lượng", elapsedDuration(payload)}
	// Never claim free usage just because an unmeasured field is absent.
	noLive := outcome == "failed_to_start" || outcome == "canceled"
	if !noLive {
		creditLabel := "Phút tạm tính"
		if payload["credit_finalized"] == true {
			creditLabel = "Phút đã dùng"
		}
		facts = append(facts, creditLabel, pending(duration(payload, "credit_used_ms", "credit_used_minutes")))
	} else if credit, ok := number(payload, "credit_used_ms"); ok && credit == 0 && payload["credit_finalized"] == true {
		facts = append(facts, "Phút đã dùng", "Không trừ phút")
	}
	button := openStudio(brand, label)
	if id := text(payload, "session_id"); known(id) {
		if _, err := uuid.Parse(id); err == nil {
			u, err := url.Parse(brand.StudioURL())
			if err == nil {
				q := u.Query()
				q.Set("module", module)
				q.Set("session", id)
				u.RawQuery = q.Encode()
				button.URL = u.String()
			}
		}
	}
	return "[Livento] " + title, emailkit.Message{Title: title, Preheader: sentence, Blocks: []emailkit.Block{emailkit.Paragraph(session), emailkit.Paragraph(sentence), emailkit.Facts(facts...)}, Button: button, Note: "Xem số liệu cập nhật trong lịch sử phiên tại Studio. Số phút có thể thay đổi khi đối soát hoàn tất."}
}

func elapsedDuration(payload map[string]any) string {
	ms, ok := number(payload, "duration_ms")
	if !ok {
		if minutes, yes := number(payload, "duration_minutes"); yes {
			ms, ok = minutes*60000, true
		}
	}
	if !ok || ms < 0 {
		return "Đang cập nhật"
	}
	if ms < 60000 {
		return fmt.Sprintf("%d giây", ms/1000)
	}
	return fmt.Sprintf("%d phút %d giây", ms/60000, (ms/1000)%60)
}

// formatCredit is the sole presentation policy for email minute quantities (the live-minute ledger kept its old internal
// name): billed live minutes, floored to one vi-VN decimal. Ledger milliseconds are unchanged.
func formatCredit(ms int64) string {
	if ms <= 0 {
		return "0 phút"
	}
	tenths := ms / 6000
	if tenths == 0 {
		return "<0,1 phút"
	}
	out := groupDigits(fmt.Sprintf("%d", tenths/10))
	if tenths%10 != 0 {
		out += fmt.Sprintf(",%d", tenths%10)
	}
	return out + " phút"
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

// duration reads minute quantities in either legacy minutes or ledger milliseconds.
// Session elapsed time uses elapsedDuration instead.
func duration(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := number(payload, key)
		if !ok {
			continue
		}
		if value < 0 {
			continue
		}
		if strings.HasSuffix(key, "_minutes") {
			value *= 60000
		}
		return formatCredit(value)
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
