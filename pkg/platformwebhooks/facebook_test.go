package platformwebhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestVerifyFacebookSignature(t *testing.T) {
	secret := "facebook-secret"
	body := []byte(`{"object":"page","entry":[{"id":"page_1","time":1710000000}]}`)

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if err := VerifyFacebookSignature(secret, body, signature); err != nil {
		t.Fatalf("expected signature to verify, got %v", err)
	}
}

func TestVerifyFacebookSignatureRejectsTamperedPayload(t *testing.T) {
	secret := "facebook-secret"
	body := []byte(`{"object":"page"}`)

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	signature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if err := VerifyFacebookSignature(secret, []byte(`{"object":"user"}`), signature); err == nil {
		t.Fatal("expected signature mismatch")
	}
}

func TestParseFacebookPayload(t *testing.T) {
	body := []byte(`{"object":"page","entry":[{"id":"page_1","time":1710000000,"changes":[{"field":"feed","value":{"item":"post"}}]}]}`)

	payload, rawMap, err := ParseFacebookPayload(body)
	if err != nil {
		t.Fatalf("ParseFacebookPayload() error = %v", err)
	}
	if payload.Object != "page" || FacebookExternalAccountID(payload) != "page_1" {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	if got := FacebookEventType(payload); got != "facebook.page.feed" {
		t.Fatalf("unexpected event type: %s", got)
	}
	if rawMap["object"] != "page" {
		t.Fatalf("expected raw map to preserve object, got %+v", rawMap)
	}
}
