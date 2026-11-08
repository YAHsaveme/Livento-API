package notification

import (
	"strings"
	"testing"
)

func TestMediaOrderEmailsRenderVietnameseAndEscapeOperatorText(t *testing.T) {
	base := map[string]any{"order_code": "AB12CD34", "order_type": "photo", "quantity": 3, "credit_amount": 15}
	cases := []struct {
		template string
		extra    map[string]any
		subject  string
		body     string
	}{
		{"media_order_received", nil, "Đã nhận đơn ảnh sản phẩm #AB12CD34", "đã trừ credit"},
		{"media_order_needs_info", map[string]any{"message": "<script>alert(1)</script> Logo màu gì?"}, "cần bạn bổ sung thông tin", "Logo màu gì?"},
		{"media_order_delivered", nil, "đã hoàn thành", "30 ngày"},
		{"media_order_fix_decided", map[string]any{"decision": "accepted"}, "Đã nhận yêu cầu sửa", "không trừ thêm credit"},
		{"media_order_fix_decided", map[string]any{"decision": "rejected", "reason": "Đúng theo form"}, "Phản hồi về yêu cầu sửa", "Đúng theo form"},
	}
	for _, c := range cases {
		payload := map[string]any{}
		for k, v := range base {
			payload[k] = v
		}
		for k, v := range c.extra {
			payload[k] = v
		}
		subject, body, plain, err := RenderMessage(c.template, payload)
		if err != nil || !strings.Contains(subject, c.subject) || !strings.Contains(body, c.body) || plain == "" {
			t.Errorf("%s: %q %v", c.template, subject, err)
		}
		if strings.Contains(body, "<script>") {
			t.Errorf("%s: operator text must be escaped", c.template)
		}
	}
	video, _, _, _ := RenderMessage("media_order_received", map[string]any{"order_code": "X", "order_type": "video", "quantity": 1})
	if !strings.Contains(video, "video") {
		t.Errorf("video subject: %s", video)
	}
}
