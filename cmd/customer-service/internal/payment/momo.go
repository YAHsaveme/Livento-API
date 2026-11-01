package payment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type MoMoConfig struct {
	Endpoint    string
	PartnerCode string
	AccessKey   string
	SecretKey   string
	PartnerName string
	StoreID     string
	RequestType string
	Timeout     time.Duration
}

type MoMo struct {
	config MoMoConfig
	client *http.Client
}

func NewMoMo(config MoMoConfig) *MoMo {
	if config.Timeout <= 0 {
		config.Timeout = 10 * time.Second
	}
	return &MoMo{config: config, client: &http.Client{Timeout: config.Timeout}}
}

func (m *MoMo) Enabled() bool {
	return m.verificationReady() && strings.TrimSpace(m.config.RequestType) != ""
}

// verificationReady keeps callbacks for existing payments independent of new-checkout settings.
func (m *MoMo) verificationReady() bool {
	endpoint, err := url.Parse(strings.TrimSpace(m.config.Endpoint))
	return err == nil && endpoint.Scheme == "https" && endpoint.Host != "" &&
		strings.TrimSpace(m.config.PartnerCode) != "" &&
		strings.TrimSpace(m.config.AccessKey) != "" &&
		strings.TrimSpace(m.config.SecretKey) != ""
}

type momoCreateRequest struct {
	PartnerCode string `json:"partnerCode"`
	PartnerName string `json:"partnerName,omitempty"`
	StoreID     string `json:"storeId,omitempty"`
	RequestID   string `json:"requestId"`
	Amount      int64  `json:"amount"`
	OrderID     string `json:"orderId"`
	OrderInfo   string `json:"orderInfo"`
	RedirectURL string `json:"redirectUrl"`
	IPNURL      string `json:"ipnUrl"`
	Lang        string `json:"lang"`
	RequestType string `json:"requestType"`
	AutoCapture bool   `json:"autoCapture"`
	ExtraData   string `json:"extraData"`
	Signature   string `json:"signature"`
}

type momoCreateResponse struct {
	RequestID  string `json:"requestId"`
	OrderID    string `json:"orderId"`
	ResultCode int    `json:"resultCode"`
	Message    string `json:"message"`
	PayURL     string `json:"payUrl"`
}

func (m *MoMo) CreateCheckout(ctx context.Context, request domain.PaymentRequest) (domain.CheckoutLink, error) {
	url, err := m.createCheckoutURL(ctx, request)
	if err != nil {
		return domain.CheckoutLink{}, err
	}
	return domain.CheckoutLink{URL: url}, nil
}

func (m *MoMo) createCheckoutURL(ctx context.Context, request domain.PaymentRequest) (string, error) {
	if !m.Enabled() {
		return "", domain.ErrProviderDisabled
	}
	if request.AmountVND < 1_000 || request.AmountVND > 10_000_000 {
		return "", fmt.Errorf("%w: amount is outside MoMo limits", domain.ErrInvalidInput)
	}
	if !validHTTPSURL(request.RedirectURL) || !validHTTPSURL(request.IPNURL) {
		return "", fmt.Errorf("%w: callback URLs must use HTTPS", domain.ErrInvalidInput)
	}

	payload := momoCreateRequest{
		PartnerCode: m.config.PartnerCode,
		PartnerName: m.config.PartnerName,
		StoreID:     m.config.StoreID,
		RequestID:   request.RequestID,
		Amount:      request.AmountVND,
		OrderID:     request.OrderID,
		OrderInfo:   request.OrderInfo,
		RedirectURL: request.RedirectURL,
		IPNURL:      request.IPNURL,
		Lang:        "vi",
		RequestType: m.config.RequestType,
		AutoCapture: true,
		ExtraData:   "",
	}
	payload.Signature = m.signCreate(payload)
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, m.config.Endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	httpResponse, err := m.client.Do(httpRequest)
	if err != nil {
		return "", fmt.Errorf("create MoMo checkout: %w", err)
	}
	defer httpResponse.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(httpResponse.Body, 64<<10))
	if err != nil {
		return "", err
	}
	if httpResponse.StatusCode < 200 || httpResponse.StatusCode >= 300 {
		return "", fmt.Errorf("MoMo returned HTTP %d", httpResponse.StatusCode)
	}
	var response momoCreateResponse
	if err := json.Unmarshal(responseBody, &response); err != nil {
		return "", fmt.Errorf("decode MoMo response: %w", err)
	}
	if response.ResultCode != 0 || !validHTTPSURL(response.PayURL) {
		return "", fmt.Errorf("MoMo checkout rejected: result=%d message=%s", response.ResultCode, response.Message)
	}
	return response.PayURL, nil
}

func (m *MoMo) signCreate(request momoCreateRequest) string {
	raw := "accessKey=" + m.config.AccessKey +
		"&amount=" + strconv.FormatInt(request.Amount, 10) +
		"&extraData=" + request.ExtraData +
		"&ipnUrl=" + request.IPNURL +
		"&orderId=" + request.OrderID +
		"&orderInfo=" + request.OrderInfo +
		"&partnerCode=" + request.PartnerCode +
		"&redirectUrl=" + request.RedirectURL +
		"&requestId=" + request.RequestID +
		"&requestType=" + request.RequestType
	return sign(raw, m.config.SecretKey)
}

type momoIPN struct {
	PartnerCode  string `json:"partnerCode"`
	OrderID      string `json:"orderId"`
	RequestID    string `json:"requestId"`
	Amount       int64  `json:"amount"`
	OrderInfo    string `json:"orderInfo"`
	OrderType    string `json:"orderType"`
	TransID      int64  `json:"transId"`
	ResultCode   int    `json:"resultCode"`
	Message      string `json:"message"`
	PayType      string `json:"payType"`
	ResponseTime int64  `json:"responseTime"`
	ExtraData    string `json:"extraData"`
	Signature    string `json:"signature"`
}

func (m *MoMo) ParseAndVerifyCallback(payload []byte) (*domain.PaymentCallback, error) {
	if !m.verificationReady() {
		return nil, domain.ErrProviderDisabled
	}
	var event momoIPN
	if err := json.Unmarshal(payload, &event); err != nil {
		return nil, fmt.Errorf("%w: malformed callback", domain.ErrInvalidInput)
	}
	if event.PartnerCode != m.config.PartnerCode || event.OrderID == "" || event.RequestID == "" || event.Amount <= 0 {
		return nil, domain.ErrInvalidInput
	}
	raw := "accessKey=" + m.config.AccessKey +
		"&amount=" + strconv.FormatInt(event.Amount, 10) +
		"&extraData=" + event.ExtraData +
		"&message=" + event.Message +
		"&orderId=" + event.OrderID +
		"&orderInfo=" + event.OrderInfo +
		"&orderType=" + event.OrderType +
		"&partnerCode=" + event.PartnerCode +
		"&payType=" + event.PayType +
		"&requestId=" + event.RequestID +
		"&responseTime=" + strconv.FormatInt(event.ResponseTime, 10) +
		"&resultCode=" + strconv.Itoa(event.ResultCode) +
		"&transId=" + strconv.FormatInt(event.TransID, 10)
	expected, err := hex.DecodeString(sign(raw, m.config.SecretKey))
	if err != nil {
		return nil, err
	}
	actual, err := hex.DecodeString(strings.TrimSpace(event.Signature))
	if err != nil || !hmac.Equal(actual, expected) {
		return nil, domain.ErrInvalidSignature
	}
	return &domain.PaymentCallback{
		Provider:              domain.PaymentProviderMoMo,
		EventKey:              event.RequestID + ":" + strconv.FormatInt(event.TransID, 10) + ":" + strconv.Itoa(event.ResultCode),
		ProviderOrderID:       event.OrderID,
		ProviderTransactionID: strconv.FormatInt(event.TransID, 10),
		AmountVND:             event.Amount,
		ResultCode:            event.ResultCode,
		Payload:               append([]byte(nil), payload...),
	}, nil
}

func sign(raw, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(raw))
	return hex.EncodeToString(mac.Sum(nil))
}

func validHTTPSURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil
}
