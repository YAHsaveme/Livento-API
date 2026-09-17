package tiktokshop

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fixtureClient(t *testing.T, server *httptest.Server) *Client {
	t.Helper()
	c, err := NewClient(Config{AppKey: "fixture-key", AppSecret: "fixture-secret", APIBaseURL: server.URL, HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return time.Unix(1789354800, 0) }
	return c
}

func TestWebhookWireContract(t *testing.T) {
	const address = "https://livento.example/api/v1/webhook/tiktok_shop"
	const body = `{"address":"https://livento.example/api/v1/webhook/tiktok_shop","event_type":"SELLER_DEAUTHORIZATION"}`
	var calls atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if r.URL.Path != webhooksPath || q.Get("shop_cipher") != "shop-cipher" || q.Get("app_key") != "fixture-key" || q.Get("timestamp") != "1789354800" || len(q) != 4 || r.Header.Get("x-tts-access-token") != "fixture-access" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong path, signed query or token header")
		}
		data, _ := io.ReadAll(r.Body)
		switch r.Method {
		case http.MethodGet:
			if len(data) != 0 || q.Get("sign") != "7b9803d4f22a276af148848d6f13a16632dba0e1a709b0d3bf9324042bb60732" {
				t.Error("GET signature mismatch")
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{"webhooks":[{"event_type":"SELLER_DEAUTHORIZATION","address":"`+address+`","create_time":1635338186,"update_time":1635338187}],"total_count":1}}`)
		case http.MethodPut:
			if string(data) != body || q.Get("sign") != "643a67f32a59119ed7874c6ed151cb2fcfa447a62f79c2b1b11945cc6d8581a9" {
				t.Error("PUT must sign the exact JSON bytes")
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
		case http.MethodDelete:
			if string(data) != `{"event_type":"SELLER_DEAUTHORIZATION"}` || q.Get("sign") != "936b9ac87bbdf9301c8e038b1471eb2389ace77c6579af24b3aeb2d74ad18ee0" {
				t.Error("DELETE must sign its event_type JSON body")
			}
			_, _ = io.WriteString(w, `{"code":0,"data":{}}`)
		default:
			t.Error("unexpected HTTP method")
		}
	}))
	defer s.Close()
	c := fixtureClient(t, s)
	list, err := c.GetShopWebhooks(t.Context(), "fixture-access", "shop-cipher")
	if err != nil || list.TotalCount != 1 || list.Webhooks[0].UpdateTime != 1635338187 {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	if err := c.UpdateShopWebhook(t.Context(), "fixture-access", "shop-cipher", EventSellerDeauthorization, address); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteShopWebhook(t.Context(), "fixture-access", "shop-cipher", EventSellerDeauthorization); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Fatal("unexpected retry")
	}
}

func TestWebhookResponseValidation(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		status     int
		want       error
		code       int
	}{
		{name: "missing code", body: `{"data":{"webhooks":[],"total_count":0}}`, want: ErrInvalidResponse},
		{name: "null code", body: `{"code":null,"data":{}}`, want: ErrInvalidResponse},
		{name: "missing data", body: `{"code":0}`, want: ErrInvalidResponse},
		{name: "null data", body: `{"code":0,"data":null}`, want: ErrInvalidResponse},
		{name: "array data", body: `{"code":0,"data":[]}`, want: ErrInvalidResponse},
		{name: "missing count", body: `{"code":0,"data":{}}`, want: ErrInvalidResponse},
		{name: "incomplete list", body: `{"code":0,"data":{"webhooks":[],"total_count":1}}`, want: ErrInvalidResponse},
		{name: "negative count", body: `{"code":0,"data":{"webhooks":[],"total_count":-1}}`, want: ErrInvalidResponse},
		{name: "invalid event", body: `{"code":0,"data":{"webhooks":[{"address":"https://example.com"}],"total_count":1}}`, want: ErrInvalidResponse},
		{name: "duplicate event", body: `{"code":0,"data":{"webhooks":[{"event_type":"NEW_MESSAGE","address":"https://a.example"},{"event_type":"NEW_MESSAGE","address":"https://b.example"}],"total_count":2}}`, want: ErrInvalidResponse},
		{name: "too large", body: `{"code":0,"data":{"webhooks":[],"total_count":0}}` + strings.Repeat(" ", maxResponseBytes), want: ErrInvalidResponse},
		{name: "trailing json", body: `{"code":0,"data":{}}{}`, want: ErrInvalidResponse},
		{name: "provider rejection", body: `{"code":105005,"message":"fixture-access fixture-secret","data":{}}`, code: 105005},
		{name: "http quota", status: 429, body: `fixture-access fixture-secret`},
		{name: "empty list", body: `{"code":0,"data":{"webhooks":[],"total_count":0}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tt.status != 0 {
					w.WriteHeader(tt.status)
				}
				_, _ = io.WriteString(w, tt.body)
			}))
			defer s.Close()
			got, err := fixtureClient(t, s).GetShopWebhooks(t.Context(), "fixture-access", "shop-cipher")
			if tt.want != nil {
				if !errors.Is(err, tt.want) || got != nil {
					t.Fatalf("result=%v err=%v", got, err)
				}
			} else if tt.code != 0 || tt.status != 0 {
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Code != tt.code {
					t.Fatalf("error=%v", err)
				}
				if tt.status != 0 && apiErr.HTTPStatus != tt.status {
					t.Fatal("lost HTTP status")
				}
			} else if err != nil || got.TotalCount != 0 || got.Webhooks == nil {
				t.Fatalf("result=%v err=%v", got, err)
			}
			if err != nil && (strings.Contains(err.Error(), "fixture-access") || strings.Contains(err.Error(), "fixture-secret")) {
				t.Fatal("credential leaked in error")
			}
			if calls.Load() != 1 {
				t.Fatal("unexpected retry")
			}
		})
	}
}

func TestWebhookValidationBeforeNetwork(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer s.Close()
	c := fixtureClient(t, s)
	for _, address := range []string{"", "http://example.com/hook", "https://user:password@example.com/hook", "https://example.com/hook#fragment", "https://example.com/" + strings.Repeat("x", 256)} {
		if err := c.UpdateShopWebhook(t.Context(), "access", "cipher", EventSellerDeauthorization, address); !errors.Is(err, ErrValidation) {
			t.Fatalf("address validation=%v", err)
		}
	}
	if err := c.UpdateShopWebhook(t.Context(), "access", "cipher", "", "https://example.com/hook"); !errors.Is(err, ErrValidation) {
		t.Fatal(err)
	}
	for _, values := range [][2]string{{"", "cipher"}, {"access", ""}, {"access\r\nInjected: true", "cipher"}} {
		if _, err := c.GetShopWebhooks(t.Context(), values[0], values[1]); !errors.Is(err, ErrValidation) {
			t.Fatal(err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid input reached provider")
	}
}

func TestWebhookRedirectNeverForwardsToken(t *testing.T) {
	var leaked atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1) }))
	defer target.Close()
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer s.Close()
	c := fixtureClient(t, s)
	_, err := c.GetShopWebhooks(t.Context(), "fixture-access", "cipher")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.HTTPStatus != 307 || leaked.Load() != 0 {
		t.Fatalf("redirect result=%v forwarded=%d", err, leaked.Load())
	}
}

func TestSignatureUsesJSONBodyAndExcludesToken(t *testing.T) {
	// Published example from TikTok Shop's "Sign your API request" guide.
	if got := SignRequest("/authorization/202309/shops", url.Values{"app_key": {"29a39d"}, "timestamp": {"1623812664"}}, nil, "e59af819cc"); got != "b596b73e0cc6de07ac26f036364178ab16b0a907af13d43f0a0cd2345f582dc8" {
		t.Fatal("official signature vector mismatch")
	}
	q := url.Values{"app_key": {"fixture-key"}, "timestamp": {"1789354800"}, "shop_cipher": {"shop-cipher"}, "access_token": {"ignored"}, "sign": {"ignored"}}
	got := SignRequest(webhooksPath, q, nil, "fixture-secret")
	if got != "7b9803d4f22a276af148848d6f13a16632dba0e1a709b0d3bf9324042bb60732" {
		t.Fatal("signature mismatch")
	}
	if q.Get("sign") != "ignored" {
		t.Fatal("signer mutated input")
	}
	if SignRequest(webhooksPath, q, []byte(`{}`), "fixture-secret") == got {
		t.Fatal("body was not signed")
	}
}

type errorTransport struct{}

func (errorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("fixture-access fixture-secret https://private.example")
}

func TestWebhookTransportErrorAndCancellation(t *testing.T) {
	c, err := NewClient(Config{AppKey: "fixture-key", AppSecret: "fixture-secret", APIBaseURL: "https://example.com", HTTPClient: &http.Client{Transport: errorTransport{}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetShopWebhooks(t.Context(), "fixture-access", "cipher"); err != ErrUnavailable {
		t.Fatalf("unsanitized error=%v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.GetShopWebhooks(ctx, "access", "cipher"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation=%v", err)
	}
	for _, base := range []string{"http://example.com", "https://user:pass@example.com", "https://example.com?token=secret", "https://example.com/prefix", "https://example.com#fragment"} {
		if _, err := NewClient(Config{AppKey: "key", AppSecret: "secret", APIBaseURL: base}); !errors.Is(err, ErrConfiguration) {
			t.Fatalf("config=%v", err)
		}
	}
}
