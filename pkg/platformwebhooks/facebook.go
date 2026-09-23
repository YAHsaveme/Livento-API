package platformwebhooks

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	FacebookSignatureHeader = "X-Hub-Signature-256"
)

type FacebookPayload struct {
	Object string          `json:"object"`
	Entry  []FacebookEntry `json:"entry"`
}

type FacebookEntry struct {
	ID        string           `json:"id"`
	Time      int64            `json:"time"`
	Changes   []FacebookChange `json:"changes,omitempty"`
	Messaging json.RawMessage  `json:"messaging,omitempty"`
}

type FacebookChange struct {
	Field string          `json:"field"`
	Value json.RawMessage `json:"value"`
}

func ParseFacebookPayload(raw []byte) (*FacebookPayload, map[string]any, error) {
	var payload FacebookPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, nil, fmt.Errorf("parse Facebook webhook payload: %w", err)
	}

	var rawMap map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&rawMap); err != nil {
		return nil, nil, fmt.Errorf("parse Facebook webhook payload map: %w", err)
	}

	return &payload, rawMap, nil
}

func VerifyFacebookSignature(appSecret string, raw []byte, signatureHeader string) error {
	appSecret = strings.TrimSpace(appSecret)
	if appSecret == "" {
		return fmt.Errorf("facebook app secret is required")
	}

	signatureHeader = strings.TrimSpace(signatureHeader)
	if signatureHeader == "" {
		return fmt.Errorf("missing %s header", FacebookSignatureHeader)
	}
	if !strings.HasPrefix(signatureHeader, "sha256=") {
		return fmt.Errorf("invalid Facebook signature scheme")
	}

	mac := hmac.New(sha256.New, []byte(appSecret))
	_, _ = mac.Write(raw)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(signatureHeader)) {
		return fmt.Errorf("facebook signature mismatch")
	}
	return nil
}

func FacebookEventType(payload *FacebookPayload) string {
	eventType := "facebook"
	if payload != nil && strings.TrimSpace(payload.Object) != "" {
		eventType += "." + strings.TrimSpace(payload.Object)
	}
	if payload == nil || len(payload.Entry) == 0 || len(payload.Entry[0].Changes) == 0 {
		return eventType
	}
	if field := strings.TrimSpace(payload.Entry[0].Changes[0].Field); field != "" {
		eventType += "." + field
	}
	return eventType
}

func FacebookExternalAccountID(payload *FacebookPayload) string {
	if payload == nil || len(payload.Entry) == 0 {
		return ""
	}
	return strings.TrimSpace(payload.Entry[0].ID)
}
