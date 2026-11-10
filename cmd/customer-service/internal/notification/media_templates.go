package notification

import (
	"unicode"

	"github.com/livento/livento/pkg/emailkit"
)

// renderMediaOrder renders the four emails of a manual photo/video order. The operator's text (a question or a rejection
// reason) is attacker-influenced like any payload value and is escaped by emailkit.
func renderMediaOrder(template string, payload map[string]any, brand emailkit.Brand) (string, emailkit.Message) {
	kind := "ảnh sản phẩm"
	if text(payload, "order_type") == "video" {
		kind = "video"
	}
	code := text(payload, "order_code")
	facts := emailkit.Facts("Mã đơn", code, "Loại", capitalize(kind), "Số lượng", text(payload, "quantity"))
	button := openStudio(brand, "Xem đơn hàng")
	switch template {
	case "media_order_received":
		return "[Livento] Đã nhận đơn " + kind + " #" + code, emailkit.Message{
			Title: "Đã nhận đơn của bạn", Preheader: "Livento đã nhận đơn " + kind + " #" + code + ".",
			Blocks: []emailkit.Block{
				emailkit.Paragraph("Chúng tôi đã nhận đơn và đã trừ số lượt tương ứng trong gói của bạn. Đội ngũ sẽ thực hiện và gửi kết quả ngay trong Studio."),
				facts, emailkit.Facts(unitLabel(payload), text(payload, "units_charged")),
			}, Button: button}
	case "media_order_needs_info":
		return "[Livento] Đơn #" + code + " cần bạn bổ sung thông tin", emailkit.Message{
			Title: "Cần bổ sung thông tin", Preheader: "Đội ngũ cần thêm thông tin để làm tiếp đơn #" + code + ".",
			Blocks: []emailkit.Block{
				emailkit.Paragraph("Để làm tiếp đơn của bạn, chúng tôi cần bạn bổ sung thông tin sau:"),
				emailkit.Callout(text(payload, "message")), facts,
			}, Button: button}
	case "media_order_delivered":
		return "[Livento] Đơn " + kind + " #" + code + " đã hoàn thành", emailkit.Message{
			Title: "Đơn hàng đã hoàn thành", Preheader: "Kết quả của đơn #" + code + " đã sẵn sàng để tải về.",
			Blocks: []emailkit.Block{
				emailkit.Paragraph("Kết quả của đơn đã sẵn sàng. Bạn có thể tải về trong Studio. Tệp được lưu 30 ngày kể từ khi giao; bạn có 7 ngày để báo một lỗi khách quan nếu có."),
				facts,
			}, Button: button}
	default: // media_order_fix_decided
		accepted := text(payload, "decision") == "accepted"
		if accepted {
			return "[Livento] Đã nhận yêu cầu sửa đơn #" + code, emailkit.Message{
				Title: "Chúng tôi sẽ làm lại cho bạn", Preheader: "Yêu cầu sửa đơn #" + code + " đã được chấp nhận.",
				Blocks: []emailkit.Block{emailkit.Paragraph("Yêu cầu sửa lỗi của bạn đã được chấp nhận. Chúng tôi làm lại miễn phí, không trừ thêm lượt."), facts}, Button: button}
		}
		return "[Livento] Phản hồi về yêu cầu sửa đơn #" + code, emailkit.Message{
			Title: "Yêu cầu sửa chưa được chấp nhận", Preheader: "Phản hồi về yêu cầu sửa đơn #" + code + ".",
			Blocks: []emailkit.Block{emailkit.Paragraph("Rất tiếc, yêu cầu sửa của bạn chưa được chấp nhận. Lý do:"), emailkit.Callout(text(payload, "reason")), facts}, Button: button}
	}
}

// unitLabel names the units a media order used, in the customer's words.
func unitLabel(payload map[string]any) string {
	if text(payload, "order_type") == "video" {
		return "Lượt tạo video đã dùng"
	}
	return "Lượt tạo ảnh đã dùng"
}

// capitalize upper-cases the first letter of a label that is written lower-case inside a sentence.
func capitalize(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return string(unicode.ToUpper(r[0])) + string(r[1:])
}
