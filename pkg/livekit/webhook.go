package livekit

import (
	"net/http"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/webhook"
)

// ParseWebhook xử lý các sự kiện Webhook được gửi về từ LiveKit
// (ví dụ: room_started, room_finished, participant_joined, participant_left...)
// Hàm này giúp parse và verify payload HTTP Request thành struct livekit.WebhookEvent
func (c *Client) ParseWebhook(req *http.Request) (*livekit.WebhookEvent, error) {
	// auth.KeyProvider nhận APIKey và trả về APISecret tương ứng để verify chữ ký webhook.
	// Vì ở đây ta dùng 1 cặp key duy nhất cho ứng dụng, ta cấu hình trực tiếp:
	keyProvider := auth.NewSimpleKeyProvider(
		c.cfg.APIKey,
		c.cfg.APISecret,
	)

	event, err := webhook.ReceiveWebhookEvent(req, keyProvider)
	if err != nil {
		return nil, err
	}

	return event, nil
}
