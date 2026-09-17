package tiktokshop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ErrConfiguration   = errors.New("TikTok Shop client configuration is invalid")
	ErrValidation      = errors.New("TikTok Shop request is invalid")
	ErrUnavailable     = errors.New("TikTok Shop is unavailable")
	ErrInvalidResponse = errors.New("TikTok Shop response is invalid")
)

const maxResponseBytes = 1 << 20

type Config struct {
	AppKey     string
	AppSecret  string
	APIBaseURL string
	HTTPClient *http.Client
}

type Client struct {
	appKey     string
	appSecret  string
	baseURL    string
	httpClient *http.Client
	now        func() time.Time
}

// APIError deliberately excludes provider messages, URLs and response bodies,
// which can echo access tokens or customer data. Callers decide retry policy.
type APIError struct {
	HTTPStatus int
	Code       int
}

func (e *APIError) Error() string {
	return fmt.Sprintf("TikTok Shop rejected request (HTTP %d, code %d)", e.HTTPStatus, e.Code)
}

func NewClient(config Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(config.APIBaseURL), "/")
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || strings.TrimSpace(config.AppKey) == "" || strings.TrimSpace(config.AppSecret) == "" {
		return nil, ErrConfiguration
	}
	h := http.Client{Timeout: 15 * time.Second}
	if config.HTTPClient != nil {
		h = *config.HTTPClient
		if h.Timeout <= 0 {
			h.Timeout = 15 * time.Second
		}
	}
	// Never forward a seller access token on a redirect, even within the same host.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{appKey: strings.TrimSpace(config.AppKey), appSecret: strings.TrimSpace(config.AppSecret), baseURL: base, httpClient: &h, now: time.Now}, nil
}

func (c *Client) do(ctx context.Context, method, path, accessToken, shopCipher string, body []byte) (json.RawMessage, error) {
	if strings.TrimSpace(accessToken) == "" || strings.ContainsAny(accessToken, "\r\n") || strings.TrimSpace(shopCipher) == "" {
		return nil, ErrValidation
	}
	query := url.Values{"app_key": {c.appKey}, "timestamp": {strconv.FormatInt(c.now().Unix(), 10)}, "shop_cipher": {shopCipher}}
	query.Set("sign", SignRequest(path, query, body, c.appSecret))
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path+"?"+query.Encode(), bytes.NewReader(body))
	if err != nil {
		return nil, ErrValidation
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-tts-access-token", accessToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{HTTPStatus: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, ErrUnavailable
	}
	if len(raw) > maxResponseBytes {
		return nil, ErrInvalidResponse
	}
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Code == nil {
		return nil, ErrInvalidResponse
	}
	if *envelope.Code != 0 {
		return nil, &APIError{HTTPStatus: resp.StatusCode, Code: *envelope.Code}
	}
	data := bytes.TrimSpace(envelope.Data)
	if len(data) == 0 || data[0] != '{' {
		return nil, ErrInvalidResponse
	}
	return data, nil
}
