package payment

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

const (
	testChecksumKey = "unit-test-checksum-key"
	// Signature of the `data` object below, computed independently (Python hmac/sha256) from the
	// key-sorted "key=value&..." string described in the PayOS webhook documentation.
	testDataSignature = "f00af879ef78a91d6e0a5d62118faa8b639f67b21937a3489fce5ee009a67048"
	// Signature of a create request, same method over
	// amount=3000&cancelUrl=https://app.example/cancel&description=LIVENTO&orderCode=100000001&returnUrl=https://app.example/ok
	testCreateSignature = "da92ccf31cf9bca4d355580e46c10d9afecc6c4563b5bb71fa68d65464dc82de"
)

const testWebhookData = `{"orderCode":123,"amount":3000,"description":"VQRIO123","accountNumber":"12345678","reference":"TF230204212323","transactionDateTime":"2023-02-04 18:25:00","currency":"VND","paymentLinkId":"124c33293c43417ab7879e14c8d9eb18","code":"00","desc":"Thành công","counterAccountBankId":"","counterAccountBankName":"","counterAccountName":"","counterAccountNumber":"","virtualAccountName":"","virtualAccountNumber":""}`

func webhook(outerCode string, success bool, data, signature string) []byte {
	b, _ := json.Marshal(map[string]any{"code": outerCode, "desc": "x", "success": success, "data": json.RawMessage(data), "signature": signature})
	return b
}

func newTestPayOS(endpoint string) *PayOS {
	return NewPayOS(PayOSConfig{Endpoint: endpoint, ClientID: "cid", APIKey: "key", ChecksumKey: testChecksumKey, Timeout: 2 * time.Second})
}

func TestPayOSWebhookWithAValidSignatureIsAccepted(t *testing.T) {
	p := newTestPayOS("https://payos.example")
	cb, err := p.ParseAndVerifyCallback(webhook("00", true, testWebhookData, testDataSignature))
	if err != nil {
		t.Fatalf("a correctly signed webhook must verify: %v", err)
	}
	if cb.Provider != domain.PaymentProviderPayOS || cb.ProviderOrderID != "123" || cb.AmountVND != 3000 ||
		cb.ResultCode != 0 || cb.PaymentLinkID != "124c33293c43417ab7879e14c8d9eb18" || cb.ProviderTransactionID != "TF230204212323" {
		t.Fatalf("unexpected callback: %+v", cb)
	}
}

func TestPayOSWebhookRejectsTamperingAndMismatches(t *testing.T) {
	p := newTestPayOS("https://payos.example")
	tamperedAmount := strings.Replace(testWebhookData, `"amount":3000`, `"amount":1`, 1)
	if _, err := p.ParseAndVerifyCallback(webhook("00", true, tamperedAmount, testDataSignature)); !errors.Is(err, domain.ErrInvalidSignature) {
		t.Fatalf("a changed amount must break the signature: %v", err)
	}
	if _, err := p.ParseAndVerifyCallback(webhook("00", true, testWebhookData, strings.Repeat("0", 64))); !errors.Is(err, domain.ErrInvalidSignature) {
		t.Fatalf("a wrong signature is refused: %v", err)
	}
	if _, err := p.ParseAndVerifyCallback(webhook("00", true, testWebhookData, "not-hex")); !errors.Is(err, domain.ErrInvalidSignature) {
		t.Fatalf("a non-hex signature is refused: %v", err)
	}
	wrongKey := NewPayOS(PayOSConfig{Endpoint: "https://payos.example", ClientID: "c", APIKey: "k", ChecksumKey: "another-key"})
	if _, err := wrongKey.ParseAndVerifyCallback(webhook("00", true, testWebhookData, testDataSignature)); !errors.Is(err, domain.ErrInvalidSignature) {
		t.Fatalf("a webhook signed with another key is refused: %v", err)
	}
	// The outer envelope is NOT signed: valid data under a failing/changed outer status must never settle.
	for _, outer := range []struct {
		code    string
		success bool
	}{{"01", true}, {"00", false}, {"99", false}} {
		if cb, err := p.ParseAndVerifyCallback(webhook(outer.code, outer.success, testWebhookData, testDataSignature)); err == nil {
			t.Fatalf("outer %+v disagrees with the signed success code and must be refused, got %+v", outer, cb)
		}
	}
	// The provider's own registration probe has no outer "success" field at all (captured from the real call): it must
	// parse, so a signed probe for no known order can be acknowledged with 200. An explicit false is still refused above.
	probe, _ := json.Marshal(map[string]any{"code": "00", "desc": "success", "data": json.RawMessage(testWebhookData), "signature": testDataSignature})
	if cb, err := p.ParseAndVerifyCallback(probe); err != nil || cb == nil || cb.ProviderOrderID != "123" {
		t.Fatalf("a signed probe without an outer success field must parse: %+v %v", cb, err)
	}
	if _, err := p.ParseAndVerifyCallback([]byte(`{}`)); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("an empty body is malformed: %v", err)
	}
	if _, err := newTestPayOS("http://insecure").ParseAndVerifyCallback(webhook("00", true, testWebhookData, testDataSignature)); !errors.Is(err, domain.ErrProviderDisabled) {
		t.Fatalf("a provider that is not enabled refuses callbacks: %v", err)
	}
}

func TestPayOSFailureCodeInsideSignedDataIsAFailedPayment(t *testing.T) {
	p := newTestPayOS("https://payos.example")
	failed := strings.Replace(testWebhookData, `"code":"00","desc"`, `"code":"01","desc"`, 1)
	failedSignature := signPayOS(canonicalPayOSData(mustMap(t, failed)), testChecksumKey)
	cb, err := p.ParseAndVerifyCallback(webhook("00", false, failed, failedSignature))
	if err != nil || cb.ResultCode == 0 {
		t.Fatalf("a signed non-success data.code is a failed event, not success: %+v %v", cb, err)
	}
}

func mustMap(t *testing.T, raw string) map[string]any {
	t.Helper()
	m, err := decodeNumberMap([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPayOSCreateSignatureMatchesTheDocumentedFormat(t *testing.T) {
	got := signPayOS("amount=3000&cancelUrl=https://app.example/cancel&description=LIVENTO&orderCode=100000001&returnUrl=https://app.example/ok", testChecksumKey)
	if got != testCreateSignature {
		t.Fatalf("create signature = %s, want %s", got, testCreateSignature)
	}
}

func TestPayOSCreateCheckoutSendsASignedRequestAndReadsTheLink(t *testing.T) {
	var sent payosCreateRequest
	var clientID, apiKey string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientID, apiKey = r.Header.Get("x-client-id"), r.Header.Get("x-api-key")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &sent)
		if r.URL.Path != "/v2/payment-requests" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"code":"00","desc":"success","data":{"paymentLinkId":"link-1","checkoutUrl":"https://pay.payos.vn/web/link-1","orderCode":100000001,"amount":3000}}`))
	}))
	defer server.Close()
	p := newTestPayOS(server.URL)
	p.client = server.Client()
	link, err := p.CreateCheckout(context.Background(), domain.PaymentRequest{
		OrderID: "100000001", AmountVND: 3000, RedirectURL: "https://app.example/ok", CancelURL: "https://app.example/cancel",
		ExpiresAt: time.Now().Add(15 * time.Minute),
	})
	if err != nil || link.URL != "https://pay.payos.vn/web/link-1" || link.PaymentLinkID != "link-1" {
		t.Fatalf("%+v %v", link, err)
	}
	if clientID != "cid" || apiKey != "key" || sent.Signature != testCreateSignature || sent.Description != "LIVENTO" || sent.ExpiredAt == 0 {
		t.Fatalf("request not signed/headed as documented: %+v id=%s key=%s", sent, clientID, apiKey)
	}
}

func TestPayOSCreateCheckoutValidatesInputsAndTheReply(t *testing.T) {
	p := newTestPayOS("https://payos.example")
	good := domain.PaymentRequest{OrderID: "100000001", AmountVND: 3000, RedirectURL: "https://a/ok", CancelURL: "https://a/c"}
	for name, mutate := range map[string]func(*domain.PaymentRequest){
		"non numeric order code": func(r *domain.PaymentRequest) { r.OrderID = "LIVENTO123" },
		"amount too small":       func(r *domain.PaymentRequest) { r.AmountVND = 10 },
		"http return url":        func(r *domain.PaymentRequest) { r.RedirectURL = "http://a/ok" },
		"missing cancel url":     func(r *domain.PaymentRequest) { r.CancelURL = "" },
	} {
		req := good
		mutate(&req)
		if _, err := p.CreateCheckout(context.Background(), req); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("%s must be invalid input: %v", name, err)
		}
	}
	rejecting := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":"20","desc":"bad"}`))
	}))
	defer rejecting.Close()
	q := newTestPayOS(rejecting.URL)
	q.client = rejecting.Client()
	if _, err := q.CreateCheckout(context.Background(), good); err == nil {
		t.Fatal("a rejected checkout must be an error")
	}
	mismatched := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":"00","data":{"paymentLinkId":"l","checkoutUrl":"https://pay/x","orderCode":999,"amount":3000}}`))
	}))
	defer mismatched.Close()
	m := newTestPayOS(mismatched.URL)
	m.client = mismatched.Client()
	if _, err := m.CreateCheckout(context.Background(), good); err == nil {
		t.Fatal("a reply for another order code must be refused")
	}
}

func TestPayOSLookupDecidesPaidFromTheAmounts(t *testing.T) {
	reply := func(body string) *PayOS {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v2/payment-requests/123" || r.Method != http.MethodGet {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		p := newTestPayOS(server.URL)
		p.client = server.Client()
		return p
	}
	paid, err := reply(`{"code":"00","data":{"id":"l","orderCode":123,"amount":3000,"amountPaid":3000,"status":"PAID","transactions":[{"reference":"R1"}]}}`).LookupPayment(context.Background(), "123")
	if err != nil || !paid.Paid || paid.AmountVND != 3000 || paid.Reference != "R1" {
		t.Fatalf("%+v %v", paid, err)
	}
	for name, body := range map[string]string{
		"nothing paid": `{"code":"00","data":{"id":"l","orderCode":123,"amount":3000,"amountPaid":0,"status":"PENDING"}}`,
		"partial":      `{"code":"00","data":{"id":"l","orderCode":123,"amount":3000,"amountPaid":1000,"status":"PENDING"}}`,
		"cancelled":    `{"code":"00","data":{"id":"l","orderCode":123,"amount":3000,"amountPaid":3000,"status":"CANCELLED"}}`,
	} {
		got, err := reply(body).LookupPayment(context.Background(), "123")
		if err != nil || got.Paid {
			t.Fatalf("%s must not be paid: %+v %v", name, got, err)
		}
	}
	if _, err := reply(`{"code":"00","data":{"id":"l","orderCode":999,"amount":3000,"amountPaid":3000}}`).LookupPayment(context.Background(), "123"); err == nil {
		t.Fatal("a lookup answering for another order code is an error")
	}
	if _, err := reply(`{"code":"101"}`).LookupPayment(context.Background(), "123"); err == nil {
		t.Fatal("a non-success lookup is an error")
	}
}

func TestPayOSWebhookNeedsASignedVNDCurrencyAndPaymentLinkID(t *testing.T) {
	p := newTestPayOS("https://payos.example")
	sign := func(raw string) string { return signPayOS(canonicalPayOSData(mustMap(t, raw)), testChecksumKey) }
	for name, mutated := range map[string]string{
		"no currency":    strings.Replace(testWebhookData, `"currency":"VND",`, ``, 1),
		"other currency": strings.Replace(testWebhookData, `"currency":"VND"`, `"currency":"USD"`, 1),
		"no link id":     strings.Replace(testWebhookData, `"paymentLinkId":"124c33293c43417ab7879e14c8d9eb18",`, ``, 1),
	} {
		if _, err := p.ParseAndVerifyCallback(webhook("00", true, mutated, sign(mutated))); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("%s must be refused even when correctly signed: %v", name, err)
		}
	}
}

func TestPayOSClientNeverFollowsRedirects(t *testing.T) {
	var leaked bool
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("x-api-key") != ""
	}))
	defer other.Close()
	redirecting := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer redirecting.Close()
	p := newTestPayOS(redirecting.URL)
	tr := redirecting.Client().Transport
	p.client = &http.Client{Transport: tr, CheckRedirect: noRedirect, Timeout: 2 * time.Second}
	if _, err := p.LookupPayment(context.Background(), "123"); err == nil {
		t.Fatal("a redirect answer is an error, not something to follow")
	}
	if leaked {
		t.Fatal("the credential headers must never reach another host")
	}
}

func TestPayOSNeedsAnExplicitHTTPSOperationalEndpoint(t *testing.T) {
	credentials := PayOSConfig{ClientID: "cid", APIKey: "key", ChecksumKey: "checksum"}
	if NewPayOS(credentials).Enabled() {
		t.Fatal("PayOS must stay disabled when the endpoint is not explicitly configured")
	}
	credentials.Endpoint = "http://payos.example"
	if NewPayOS(credentials).Enabled() {
		t.Fatal("PayOS must reject a non-HTTPS endpoint")
	}
	credentials.Endpoint = "https://payos.example"
	if !NewPayOS(credentials).Enabled() {
		t.Fatal("complete explicit PayOS configuration must be enabled")
	}
}
