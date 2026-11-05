package payment

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func TestMoMoParseAndVerifyCallback(t *testing.T) {
	provider := NewMoMo(MoMoConfig{
		Endpoint:    "https://test-payment.momo.vn/v2/gateway/api/create",
		PartnerCode: "partner", AccessKey: "access", SecretKey: "secret",
	})
	event := momoIPN{
		PartnerCode: "partner", OrderID: "LIVENTO123", RequestID: "req-1",
		Amount: 100000, OrderInfo: "Goi LIVENTO", OrderType: "momo_wallet",
		TransID: 88, ResultCode: 0, Message: "Successful.", PayType: "qr",
		ResponseTime: 1700000000000,
	}
	raw := "accessKey=access&amount=100000&extraData=&message=Successful.&orderId=LIVENTO123" +
		"&orderInfo=Goi LIVENTO&orderType=momo_wallet&partnerCode=partner&payType=qr" +
		"&requestId=req-1&responseTime=1700000000000&resultCode=0&transId=88"
	event.Signature = sign(raw, "secret")
	payload, _ := json.Marshal(event)

	callback, err := provider.ParseAndVerifyCallback(payload)
	if err != nil {
		t.Fatalf("ParseAndVerifyCallback() error = %v", err)
	}
	if callback.ProviderOrderID != event.OrderID || callback.AmountVND != event.Amount {
		t.Fatalf("callback = %#v", callback)
	}

	event.Signature = strconv.FormatInt(123, 16)
	payload, _ = json.Marshal(event)
	_, err = provider.ParseAndVerifyCallback(payload)
	if !errors.Is(err, domain.ErrInvalidSignature) {
		t.Fatalf("invalid signature error = %v", err)
	}
}

func TestMoMoDisabledWithoutCredentials(t *testing.T) {
	if NewMoMo(MoMoConfig{}).Enabled() {
		t.Fatal("provider unexpectedly enabled")
	}
}

func TestMoMoCheckoutNeedsExplicitRequestTypeButCallbacksStayVerifiable(t *testing.T) {
	base := MoMoConfig{
		Endpoint:    "https://test-payment.momo.vn/v2/gateway/api/create",
		PartnerCode: "partner", AccessKey: "access", SecretKey: "secret",
		PartnerName: "LIVENTO", StoreID: "LIVENTO",
	}
	if NewMoMo(base).Enabled() {
		t.Fatal("checkout must stay disabled until request type is explicitly configured")
	}
	base.RequestType = "captureWallet"
	if !NewMoMo(base).Enabled() {
		t.Fatal("complete explicit MoMo checkout configuration must be enabled")
	}
}
