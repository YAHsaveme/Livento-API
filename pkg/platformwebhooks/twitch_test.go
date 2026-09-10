package platformwebhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"
)

func TestVerifyTwitchEventSubSignature(t *testing.T) {
	now := time.Date(2026, 7, 31, 12, 0, 0, 0, time.UTC)
	timestamp := now.Add(-time.Minute).Format(time.RFC3339)
	body := []byte(`{"subscription":{"type":"channel.chat.message"},"event":{"broadcaster_user_id":"42"}}`)
	messageID := "message-1"
	mac := hmac.New(sha256.New, []byte("eventsub-secret"))
	_, _ = mac.Write([]byte(messageID + timestamp))
	_, _ = mac.Write(body)
	signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if err := VerifyTwitchEventSubSignature("eventsub-secret", messageID, timestamp, signature, body, now); err != nil {
		t.Fatalf("VerifyTwitchEventSubSignature() error = %v", err)
	}
	if err := VerifyTwitchEventSubSignature("eventsub-secret", messageID, now.Add(-11*time.Minute).Format(time.RFC3339), signature, body, now); err == nil {
		t.Fatal("expected stale message to be rejected")
	}
}

func TestParseTwitchChatMessageUsesProviderSpecificContract(t *testing.T) {
	body := []byte(`{
		"subscription":{"id":"sub-1","type":"channel.chat.message","version":"1","condition":{"broadcaster_user_id":"42"}},
		"event":{"broadcaster_user_id":"42","chatter_user_id":"7","chatter_user_login":"viewer","chatter_user_name":"Viewer","message_id":"message-1","message":{"text":"Xin chao LIVENTO"},"message_type":"text"}
	}`)
	envelope, _, err := ParseTwitchEventSub(body)
	if err != nil {
		t.Fatal(err)
	}
	message, err := ParseTwitchChatMessage(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if message.BroadcasterUserID != "42" || message.MessageID != "message-1" || message.Text != "Xin chao LIVENTO" {
		t.Fatalf("unexpected parsed message: %+v", message)
	}
	if TwitchExternalAccountID(envelope) != "42" {
		t.Fatalf("external account = %q", TwitchExternalAccountID(envelope))
	}
}
