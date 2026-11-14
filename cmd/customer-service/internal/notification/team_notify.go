package notification

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/mail"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/pkg/emailkit"
)

// MaxTeamRecipients caps MEDIA_ORDERS_TEAM_NOTIFY_EMAILS.
const MaxTeamRecipients = 5

// ParseTeamEmails reads a comma-separated list of bare addresses (no display names, no control characters, at most
// MaxTeamRecipients, duplicates dropped). Any bad entry rejects the whole list so a typo is noticed, never half-applied.
func ParseTeamEmails(raw string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		addr, err := mail.ParseAddress(item)
		if err != nil || addr.Address != item || len(item) > 254 || strings.ContainsAny(item, "\r\n<>\"") {
			return nil, fmt.Errorf("invalid team notify address %q", item)
		}
		if key := strings.ToLower(item); !seen[key] {
			seen[key] = true
			out = append(out, item)
		}
	}
	if len(out) > MaxTeamRecipients {
		return nil, fmt.Errorf("at most %d team notify addresses", MaxTeamRecipients)
	}
	return out, nil
}

// TeamNotifier queues internal order emails to a fixed list of addresses (repository.MediaTeamNotifier). The rows belong
// to the order's tenant but have no recipient user.
type TeamNotifier struct {
	outbox   repository.EmailOutbox
	emails   []string
	adminURL string
}

// NewTeamNotifier returns nil (feature off) when there is nobody to tell. adminURL is optional and must be https.
func NewTeamNotifier(outbox repository.EmailOutbox, emails []string, adminURL string) *TeamNotifier {
	if len(emails) == 0 {
		return nil
	}
	adminURL = strings.TrimSpace(adminURL)
	if u, err := url.Parse(adminURL); err != nil || u.Scheme != "https" || u.Host == "" {
		adminURL = ""
	}
	return &TeamNotifier{outbox: outbox, emails: emails, adminURL: adminURL}
}

// MediaTeamEvent queues one message per address. The key is template + order/version + a hash of the address, so a retry
// queues nothing new and the address itself never lands in the key.
func (n *TeamNotifier) MediaTeamEvent(ctx context.Context, tx pgx.Tx, tenantID, template string, payload map[string]any, dedupe string) error {
	return n.TeamEvent(ctx, tx, tenantID, template, payload, dedupe)
}

// TeamEvent is the generic form of MediaTeamEvent (new customer feedback uses it too): one message per address, keyed by
// template + event + a hash of the address, so a retry queues nothing new and the address itself never lands in the key.
func (n *TeamNotifier) TeamEvent(ctx context.Context, tx pgx.Tx, tenantID, template string, payload map[string]any, dedupe string) error {
	if n.adminURL != "" {
		payload["admin_url"] = n.adminURL
	}
	for _, to := range n.emails {
		sum := sha256.Sum256([]byte(strings.ToLower(to)))
		err := n.outbox.Enqueue(ctx, tx, domain.NewSystemEmail{
			TenantID: tenantID, ToEmail: to, Template: template, Payload: payload,
			DedupeKey: template + ":" + dedupe + ":" + hex.EncodeToString(sum[:6]),
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// renderMediaTeam renders the internal notices. It carries no customer contact, brief text or file link; the product
// name is customer-typed and is escaped by emailkit (and kept out of the subject).
func renderMediaTeam(template string, payload map[string]any, _ emailkit.Brand) (string, emailkit.Message) {
	kind := "ảnh"
	if text(payload, "order_type") == "video" {
		kind = "video"
	}
	code := text(payload, "order_code")
	subject, title, intro := "[Livento] Đơn "+kind+" mới #"+code, "Có đơn mới", "Khách vừa tạo một đơn "+kind+" mới."
	switch template {
	case "media_team_info_replied":
		subject, title, intro = "[Livento] Khách đã bổ sung đơn #"+code, "Khách đã bổ sung thông tin", "Khách đã trả lời yêu cầu bổ sung của đơn "+kind+" này."
	case "media_team_fix_requested":
		subject, title, intro = "[Livento] Khách yêu cầu sửa đơn #"+code, "Khách yêu cầu sửa", "Khách vừa gửi yêu cầu sửa lỗi cho đơn "+kind+" này."
	}
	pairs := []string{"Mã đơn", code, "Loại", capitalize(kind), "Số lượng", text(payload, "quantity"),
		"Sản phẩm", text(payload, "product_name"), "Ngành hàng", text(payload, "product_type"),
		"Hạn giao theo cam kết", text(payload, "due_hours") + " giờ làm việc"}
	msg := emailkit.Message{Title: title, Preheader: intro, Blocks: []emailkit.Block{emailkit.Paragraph(intro), emailkit.Facts(pairs...)}}
	if u := text(payload, "admin_url"); strings.HasPrefix(u, "https://") {
		msg.Button = &emailkit.Button{Label: "Mở hàng đợi", URL: u}
	}
	return subject, msg
}

// renderFeedbackTeam renders the new-feedback notice. It shows exactly what the admin Feedback page shows (category,
// rating, a bounded excerpt, workspace, time, follow-up consent) and nothing more — no contact details. The workspace
// name and the excerpt are customer-typed text and are escaped by emailkit (and kept out of the subject).
func renderFeedbackTeam(_ string, payload map[string]any, _ emailkit.Brand) (string, emailkit.Message) {
	intro := "Một khách hàng vừa gửi một góp ý mới từ Studio."
	msg := emailkit.Message{Title: "Có góp ý mới", Preheader: intro, Blocks: []emailkit.Block{
		emailkit.Paragraph(intro),
		emailkit.Facts(
			"Loại góp ý", feedbackCategory(text(payload, "category")),
			"Số sao", feedbackStars(payload),
			"Nội dung", text(payload, "message_excerpt"),
			"Không gian làm việc", text(payload, "workspace_name"),
			"Thời điểm", timeText(payload, "created_at"),
			"Đồng ý liên hệ lại", feedbackFollowUp(payload),
		)}}
	if u := text(payload, "admin_url"); strings.HasPrefix(u, "https://") {
		msg.Button = &emailkit.Button{Label: "Mở trang Góp ý", URL: u}
	}
	return "[Livento] Góp ý mới", msg
}

// feedbackCategory renders the closed category set of customer_feedback in Vietnamese; anything outside the set stays unknown.
func feedbackCategory(code string) string {
	switch code {
	case "product":
		return "Sản phẩm"
	case "livestream":
		return "Livestream"
	case "ai_quality":
		return "Chất lượng AI"
	case "billing":
		return "Thanh toán"
	case "usability":
		return "Tiện dụng"
	case "support":
		return "Hỗ trợ"
	case "other":
		return "Khác"
	}
	return domain.UnknownValue
}

// feedbackStars renders an optional 1–5 rating. No rating is the customer's choice, not a measurement gap, so it never
// shows the unknown marker and never shows 0.
func feedbackStars(payload map[string]any) string {
	if stars, ok := number(payload, "rating"); ok && stars >= 1 && stars <= 5 {
		return fmt.Sprintf("%d/5 sao", stars)
	}
	return "Không đánh giá sao"
}

// feedbackFollowUp renders whether the customer allows a follow-up contact.
func feedbackFollowUp(payload map[string]any) string {
	if payload["allow_follow_up"] == true {
		return "Có"
	}
	return "Không"
}
