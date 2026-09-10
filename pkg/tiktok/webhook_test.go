package tiktok

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"testing"
	"time"
)

func TestVerifyWebhookSignature(t *testing.T) {
	secret := "test-client-secret"
	body := `{"client_key":"abc","event":"minis.trade_order.redeem.success","create_time":1710000000,"user_openid":"oid","content":"{}"}`
	ts := strconv.FormatInt(time.Now().Unix(), 10)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "." + body))
	sig := hex.EncodeToString(mac.Sum(nil))

	header := "t=" + ts + ",s=" + sig
	if err := VerifyWebhookSignature(secret, header, body); err != nil {
		t.Fatalf("expected valid signature, got %v", err)
	}
}

func TestVerifyWebhookSignatureRejectsTamperedBody(t *testing.T) {
	secret := "test-client-secret"
	body := `{"client_key":"abc"}`
	ts := strconv.FormatInt(time.Now().Unix(), 10)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "." + body))
	sig := hex.EncodeToString(mac.Sum(nil))

	header := "t=" + ts + ",s=" + sig
	if err := VerifyWebhookSignature(secret, header, body+"tampered"); err == nil {
		t.Fatal("expected signature mismatch error")
	}
}

func TestParseOrderRedeemContent(t *testing.T) {
	content := `{"trade_order_id":"tt_1","order_id":"KOL-1","is_sandbox":true}`
	parsed, err := ParseOrderRedeemContent(content)
	if err != nil {
		t.Fatalf("ParseOrderRedeemContent() error = %v", err)
	}
	if parsed.TradeOrderID != "tt_1" || parsed.OrderID != "KOL-1" || !parsed.IsSandbox {
		t.Fatalf("unexpected parsed content: %+v", parsed)
	}
}
