package payment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// PayOS integration (https://payos.vn/docs). Verified against the public documentation on
// 2026-10-16; re-check before changing: signature rules, create/lookup fields and the status values.
//
//   - Create:  POST {endpoint}/v2/payment-requests, headers x-client-id / x-api-key, body signed with
//     HMAC-SHA256(checksumKey) over "amount=&cancelUrl=&description=&orderCode=&returnUrl=".
//   - Webhook: {code, desc, success, data{...}, signature}. ONLY `data` is signed: keys sorted
//     alphabetically, "key=value" joined by "&", HMAC-SHA256 hex with the checksum key. The outer
//     code/desc/success are NOT signed, so success is decided from the signed data.code.
//   - Lookup:  GET {endpoint}/v2/payment-requests/{orderCode} (amount, amountPaid, status, transactions).
type PayOS struct {
	config PayOSConfig
	client *http.Client
}

type PayOSConfig struct {
	Endpoint    string
	ClientID    string
	APIKey      string
	ChecksumKey string
	Timeout     time.Duration
}

const (
	payosDescription = "LIVENTO" // up to 9 characters for bank accounts not linked through payOS
	payosMaxBody     = 64 << 10
	payosSuccessCode = "00"
)

func NewPayOS(config PayOSConfig) *PayOS {
	if config.Timeout <= 0 {
		config.Timeout = 10 * time.Second
	}
	config.Endpoint = strings.TrimRight(strings.TrimSpace(config.Endpoint), "/")
	return &PayOS{config: config, client: &http.Client{Timeout: config.Timeout, CheckRedirect: noRedirect}}
}

func (p *PayOS) Enabled() bool {
	endpoint, err := url.Parse(p.config.Endpoint)
	return err == nil && endpoint.Scheme == "https" && endpoint.Host != "" &&
		strings.TrimSpace(p.config.ClientID) != "" && strings.TrimSpace(p.config.APIKey) != "" &&
		strings.TrimSpace(p.config.ChecksumKey) != ""
}

type payosCreateRequest struct {
	OrderCode   int64  `json:"orderCode"`
	Amount      int64  `json:"amount"`
	Description string `json:"description"`
	CancelURL   string `json:"cancelUrl"`
	ReturnURL   string `json:"returnUrl"`
	ExpiredAt   int64  `json:"expiredAt,omitempty"`
	Signature   string `json:"signature"`
}

type payosCreateResponse struct {
	Code string `json:"code"`
	Desc string `json:"desc"`
	Data *struct {
		PaymentLinkID string `json:"paymentLinkId"`
		CheckoutURL   string `json:"checkoutUrl"`
		OrderCode     int64  `json:"orderCode"`
		Amount        int64  `json:"amount"`
	} `json:"data"`
}

func (p *PayOS) CreateCheckout(ctx context.Context, request domain.PaymentRequest) (domain.CheckoutLink, error) {
	if !p.Enabled() {
		return domain.CheckoutLink{}, domain.ErrProviderDisabled
	}
	orderCode, err := strconv.ParseInt(request.OrderID, 10, 64)
	if err != nil || orderCode < 1 || orderCode > 9_007_199_254_740_991 {
		return domain.CheckoutLink{}, fmt.Errorf("%w: PayOS orderCode must be a positive integer", domain.ErrInvalidInput)
	}
	if request.AmountVND < 1_000 || request.AmountVND > 500_000_000 {
		return domain.CheckoutLink{}, fmt.Errorf("%w: amount is outside PayOS limits", domain.ErrInvalidInput)
	}
	if !validHTTPSURL(request.RedirectURL) || !validHTTPSURL(request.CancelURL) {
		return domain.CheckoutLink{}, fmt.Errorf("%w: return and cancel URLs must use HTTPS", domain.ErrInvalidInput)
	}
	payload := payosCreateRequest{
		OrderCode: orderCode, Amount: request.AmountVND, Description: payosDescription,
		CancelURL: request.CancelURL, ReturnURL: request.RedirectURL,
	}
	if !request.ExpiresAt.IsZero() && request.ExpiresAt.After(time.Now()) && request.ExpiresAt.Unix() < 1<<31-1 {
		payload.ExpiredAt = request.ExpiresAt.Unix()
	}
	payload.Signature = signPayOS(fmt.Sprintf("amount=%d&cancelUrl=%s&description=%s&orderCode=%d&returnUrl=%s",
		payload.Amount, payload.CancelURL, payload.Description, payload.OrderCode, payload.ReturnURL), p.config.ChecksumKey)
	body, err := json.Marshal(payload)
	if err != nil {
		return domain.CheckoutLink{}, err
	}
	responseBody, status, err := p.do(ctx, http.MethodPost, "/v2/payment-requests", body)
	if err != nil {
		return domain.CheckoutLink{}, fmt.Errorf("create PayOS checkout: %w", err)
	}
	if status < 200 || status >= 300 {
		return domain.CheckoutLink{}, fmt.Errorf("PayOS returned HTTP %d", status)
	}
	var response payosCreateResponse
	if err := json.Unmarshal(responseBody, &response); err != nil {
		return domain.CheckoutLink{}, fmt.Errorf("decode PayOS response: %w", err)
	}
	if response.Code != payosSuccessCode || response.Data == nil || !validHTTPSURL(response.Data.CheckoutURL) ||
		response.Data.PaymentLinkID == "" || response.Data.OrderCode != orderCode {
		return domain.CheckoutLink{}, fmt.Errorf("PayOS checkout rejected: code=%s", response.Code)
	}
	return domain.CheckoutLink{URL: response.Data.CheckoutURL, PaymentLinkID: response.Data.PaymentLinkID}, nil
}

type payosWebhook struct {
	Code string `json:"code"`
	Desc string `json:"desc"`
	// Success is a pointer on purpose: PayOS's registration probe (the "confirm webhook" test call) has NO outer success
	// field. Absent is not "false": only an explicit false disagrees with the signed data.
	Success   *bool           `json:"success"`
	Data      json.RawMessage `json:"data"`
	Signature string          `json:"signature"`
}

// ParseAndVerifyCallback verifies the signature over `data` and maps the SIGNED data.code to the
// result. The unsigned outer code/success only have to agree with it (they cannot make a payment
// succeed): a tampered outer status on valid data is rejected, never trusted.
func (p *PayOS) ParseAndVerifyCallback(payload []byte) (*domain.PaymentCallback, error) {
	if !p.Enabled() {
		return nil, domain.ErrProviderDisabled
	}
	var hook payosWebhook
	if err := json.Unmarshal(payload, &hook); err != nil || len(hook.Data) == 0 || string(hook.Data) == "null" || hook.Signature == "" {
		return nil, fmt.Errorf("%w: malformed callback", domain.ErrInvalidInput)
	}
	data, err := decodeNumberMap(hook.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed callback data", domain.ErrInvalidInput)
	}
	expected := mac(canonicalPayOSData(data), p.config.ChecksumKey)
	actual, err := hex.DecodeString(strings.TrimSpace(hook.Signature))
	if err != nil || !hmac.Equal(actual, expected) {
		return nil, domain.ErrInvalidSignature
	}
	orderCode, okOrder := intField(data, "orderCode")
	amount, okAmount := intField(data, "amount")
	dataCode, _ := data["code"].(string)
	if !okOrder || !okAmount || orderCode < 1 || amount < 1 || dataCode == "" {
		return nil, fmt.Errorf("%w: incomplete callback data", domain.ErrInvalidInput)
	}
	// The signed currency must be present and VND; the signed payment link id must be present so it can
	// be compared with the one saved at checkout and the one the lookup reports.
	if currency, _ := data["currency"].(string); currency != "VND" {
		return nil, fmt.Errorf("%w: currency must be VND", domain.ErrInvalidInput)
	}
	if id, _ := data["paymentLinkId"].(string); id == "" {
		return nil, fmt.Errorf("%w: missing payment link id", domain.ErrInvalidInput)
	}
	result := 1
	// Success needs the signed inner code AND an agreeing outer envelope.
	if dataCode == payosSuccessCode && hook.Code == payosSuccessCode && (hook.Success == nil || *hook.Success) {
		result = 0
	} else if dataCode == payosSuccessCode {
		return nil, fmt.Errorf("%w: outer status disagrees with signed data", domain.ErrInvalidInput)
	}
	linkID, _ := data["paymentLinkId"].(string)
	reference, _ := data["reference"].(string)
	return &domain.PaymentCallback{
		Provider:              domain.PaymentProviderPayOS,
		EventKey:              "payos:" + strconv.FormatInt(orderCode, 10) + ":" + linkID + ":" + reference + ":" + dataCode,
		ProviderOrderID:       strconv.FormatInt(orderCode, 10),
		ProviderTransactionID: reference,
		PaymentLinkID:         linkID,
		AmountVND:             amount,
		ResultCode:            result,
		Payload:               append([]byte(nil), payload...),
		Evidence:              payosEvidence(domain.ProvenancePayOSWebhook, data),
	}, nil
}

// payosEvidence reads the movement facts from SIGNED webhook data (or an authenticated lookup transaction): the bank
// time (local Vietnamese time, no zone), the receiving account and the payer as printed by the bank.
func payosEvidence(provenance string, data map[string]any) domain.SettlementEvidence {
	text := func(key string) string {
		v, _ := data[key].(string)
		return strings.TrimSpace(v)
	}
	raw := text("transactionDateTime")
	return domain.SettlementEvidence{
		Provenance:          provenance,
		EffectiveAt:         domain.ParseBankLocalTime(raw),
		EffectiveAtRaw:      raw,
		BeneficiaryAccount:  text("accountNumber"),
		CounterpartyName:    text("counterAccountName"),
		CounterpartyAccount: text("counterAccountNumber"),
		CounterpartyBank:    text("counterAccountBankName"),
	}
}

type payosLookupResponse struct {
	Code string `json:"code"`
	Data *struct {
		ID           string     `json:"id"`
		OrderCode    int64      `json:"orderCode"`
		Amount       int64      `json:"amount"`
		AmountPaid   int64      `json:"amountPaid"`
		Status       string     `json:"status"`
		Transactions []payosTxn `json:"transactions"`
	} `json:"data"`
}

type payosTxn struct {
	Reference              string  `json:"reference"`
	TransactionDateTime    string  `json:"transactionDateTime"`
	AccountNumber          string  `json:"accountNumber"`
	CounterAccountName     *string `json:"counterAccountName"`
	CounterAccountNumber   *string `json:"counterAccountNumber"`
	CounterAccountBankName *string `json:"counterAccountBankName"`
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// LookupPayment asks PayOS about an order. "Paid" is decided from the documented amounts
// (amountPaid covers amount) and a non-cancelled status, not from a status literal the public
// documentation does not list.
func (p *PayOS) LookupPayment(ctx context.Context, providerOrderID string) (*domain.PaymentLookupResult, error) {
	if !p.Enabled() {
		return nil, domain.ErrProviderDisabled
	}
	orderCode, err := strconv.ParseInt(providerOrderID, 10, 64)
	if err != nil || orderCode < 1 {
		return nil, fmt.Errorf("%w: invalid PayOS order code", domain.ErrInvalidInput)
	}
	body, status, err := p.do(ctx, http.MethodGet, "/v2/payment-requests/"+strconv.FormatInt(orderCode, 10), nil)
	if err != nil {
		return nil, fmt.Errorf("lookup PayOS payment: %w", err)
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("PayOS lookup returned HTTP %d", status)
	}
	var response payosLookupResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("decode PayOS lookup: %w", err)
	}
	if response.Code != payosSuccessCode || response.Data == nil || response.Data.OrderCode != orderCode {
		return nil, fmt.Errorf("PayOS lookup rejected: code=%s", response.Code)
	}
	d := response.Data
	result := &domain.PaymentLookupResult{AmountVND: d.Amount, PaymentLinkID: d.ID,
		Evidence: domain.SettlementEvidence{Provenance: domain.ProvenancePayOSReconcile}}
	if len(d.Transactions) > 0 {
		t := d.Transactions[0]
		result.Reference = t.Reference
		result.Evidence = payosEvidence(domain.ProvenancePayOSReconcile, map[string]any{
			"transactionDateTime": t.TransactionDateTime, "accountNumber": t.AccountNumber,
			"counterAccountName": deref(t.CounterAccountName), "counterAccountNumber": deref(t.CounterAccountNumber),
			"counterAccountBankName": deref(t.CounterAccountBankName),
		})
	}
	result.Paid = d.Amount > 0 && d.AmountPaid >= d.Amount && !strings.EqualFold(d.Status, "CANCELLED")
	return result, nil
}

func (p *PayOS) do(ctx context.Context, method, path string, body []byte) ([]byte, int, error) {
	request, err := http.NewRequestWithContext(ctx, method, p.config.Endpoint+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	request.Header.Set("x-client-id", p.config.ClientID)
	request.Header.Set("x-api-key", p.config.APIKey)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := p.client.Do(request)
	if err != nil {
		return nil, 0, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, payosMaxBody))
	return data, response.StatusCode, err
}

// canonicalPayOSData builds the signed string: keys sorted alphabetically, "key=value" joined with
// "&"; null becomes an empty string; arrays/objects are compact JSON with sorted keys.
func canonicalPayOSData(data map[string]any) string {
	keys := make([]string, 0, len(data))
	for key := range data {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+payosValue(data[key]))
	}
	return strings.Join(parts, "&")
}

func payosValue(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		if v == "null" || v == "undefined" {
			return ""
		}
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	default:
		encoded, err := json.Marshal(v) // json.Marshal sorts map keys
		if err != nil {
			return ""
		}
		return string(encoded)
	}
}

func decodeNumberMap(raw []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var out map[string]any
	if err := decoder.Decode(&out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("empty data")
	}
	return out, nil
}

func intField(data map[string]any, key string) (int64, bool) {
	number, ok := data[key].(json.Number)
	if !ok {
		return 0, false
	}
	value, err := strconv.ParseInt(number.String(), 10, 64)
	return value, err == nil
}

// noRedirect refuses every redirect: the x-client-id / x-api-key headers must never follow a
// redirect to another host (or from HTTPS to HTTP).
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func mac(raw, secret string) []byte {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(raw))
	return h.Sum(nil)
}

func signPayOS(raw, secret string) string {
	return hex.EncodeToString(mac(raw, secret))
}
