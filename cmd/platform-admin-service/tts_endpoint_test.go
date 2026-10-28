package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type runtimeStub struct {
	srv                         *httptest.Server
	status                      int
	body                        string
	gotMethod, gotPath, gotBody string
	gotSecret, gotActor         string
	calls                       int
}

func newRuntimeStub(t *testing.T, status int, body string) *runtimeStub {
	t.Helper()
	s := &runtimeStub{status: status, body: body}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		raw, _ := io.ReadAll(r.Body)
		s.gotMethod, s.gotPath, s.gotBody = r.Method, r.URL.Path, string(raw)
		s.gotSecret, s.gotActor = r.Header.Get("X-Livento-Tts-Admin"), r.Header.Get("X-Livento-Actor")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func ttsHandler(t *testing.T, stub *runtimeStub) (http.Handler, *stubRepository, string) {
	t.Helper()
	c := testConfig()
	if stub != nil {
		c.RuntimeBaseURL, c.TTSAdminSecret = stub.srv.URL, strings.Repeat("g", 40)
	}
	store := &stubRepository{}
	return newHandler(c, store, time.Now), store, adminToken(t, c)
}

const ttsState = `{"base_url":"http://203.0.113.9:52226","source":"override","env_base_url":"http://203.0.113.1:1","updated_by":"admin","updated_at":"2026-10-28T01:00:00+00:00","reachable":true}`

func TestTTSEndpointIsOffWithoutRuntimeConfig(t *testing.T) {
	h, _, tok := ttsHandler(t, nil)
	if w := liveCall(h, "GET", ttsEndpointPath, tok, ""); w.Code != 404 {
		t.Fatalf("%d", w.Code)
	}
}

func TestTTSEndpointReadForwardsSecretAndActorAndAudits(t *testing.T) {
	stub := newRuntimeStub(t, 200, ttsState)
	h, store, tok := ttsHandler(t, stub)
	w := liveCall(h, "GET", ttsEndpointPath, tok, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"base_url":"http://203.0.113.9:52226"`) || !strings.Contains(w.Body.String(), `"reachable":true`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if stub.gotMethod != "GET" || stub.gotPath != "/api/v1/tts/endpoint" || stub.gotSecret != strings.Repeat("g", 40) || stub.gotActor == "" {
		t.Fatalf("%+v", stub)
	}
	if a := store.audits[len(store.audits)-1]; a.Route != "tts-endpoint" || a.Outcome != "allowed" {
		t.Fatalf("%+v", a)
	}
	if w := liveCall(h, "GET", ttsEndpointPath+"?x=1", tok, ""); w.Code != 404 {
		t.Fatalf("query string must be refused: %d", w.Code)
	}
}

func TestTTSEndpointChangeForwardsAddressAndAuditsAsCommand(t *testing.T) {
	stub := newRuntimeStub(t, 200, ttsState)
	h, store, tok := ttsHandler(t, stub)
	w := liveCall(h, "PUT", ttsEndpointPath, tok, `{"base_url":" http://203.0.113.9:52226 "}`)
	if w.Code != 200 || stub.gotMethod != "PUT" || stub.gotBody != `{"base_url":"http://203.0.113.9:52226"}` {
		t.Fatalf("%d %s %+v", w.Code, w.Body.String(), stub)
	}
	if a := store.audits[len(store.audits)-1]; a.Route != "tts-commands" || a.Outcome != "allowed" {
		t.Fatalf("%+v", a)
	}
}

func TestTTSEndpointClearUsesDeleteAndAuditsAsCommand(t *testing.T) {
	stub := newRuntimeStub(t, 200, strings.Replace(ttsState, `"override"`, `"env"`, 1))
	h, store, tok := ttsHandler(t, stub)
	if w := liveCall(h, "DELETE", ttsEndpointPath, tok, ""); w.Code != 200 || stub.gotMethod != "DELETE" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if a := store.audits[len(store.audits)-1]; a.Route != "tts-commands" {
		t.Fatalf("%+v", a)
	}
}

func TestTTSEndpointRejectsMalformedChangeBeforeForwarding(t *testing.T) {
	stub := newRuntimeStub(t, 200, ttsState)
	h, store, tok := ttsHandler(t, stub)
	for _, body := range []string{``, `{}`, `{"base_url":""}`, `{"base_url":"http://a b"}`, `{"base_url":"http://x","extra":1}`, `{"base_url":"` + strings.Repeat("a", 300) + `"}`, `{"base_url":"http://tĂ©st"}`} {
		if w := liveCall(h, "PUT", ttsEndpointPath, tok, body); w.Code != 400 {
			t.Fatalf("%q -> %d", body, w.Code)
		}
		if a := store.audits[len(store.audits)-1]; a.Route != "tts-commands" || a.Outcome != "invalid_request" {
			t.Fatalf("%+v", a)
		}
	}
	if stub.calls != 0 {
		t.Fatalf("malformed requests reached the Runtime: %d", stub.calls)
	}
}

func TestTTSEndpointMapsRuntimeAnswers(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   int
		code   string
	}{
		{422, `{"error":{"code":"invalid_base_url","message":"x"}}`, 422, "TTS_ENDPOINT_INVALID"},
		{422, `{"error":{"code":"tts_unreachable","message":"x"}}`, 422, "TTS_ENDPOINT_UNREACHABLE"},
		{409, `{"error":{"code":"tts_not_remote","message":"x"}}`, 409, "TTS_ENDPOINT_NOT_REMOTE"},
		{403, `{"error":{"code":"tts_admin_forbidden"}}`, 503, "TTS_ENDPOINT_UNAVAILABLE"},
		{404, `{"error":{"code":"not_found"}}`, 503, "TTS_ENDPOINT_UNAVAILABLE"},
		{503, `{"error":{"code":"tts_endpoint_store_unavailable"}}`, 503, "TTS_ENDPOINT_UNAVAILABLE"},
		{200, `not json`, 503, "TTS_ENDPOINT_UNAVAILABLE"},
	}
	for _, c := range cases {
		h, _, tok := ttsHandler(t, newRuntimeStub(t, c.status, c.body))
		w := liveCall(h, "PUT", ttsEndpointPath, tok, `{"base_url":"http://203.0.113.9:1"}`)
		if w.Code != c.want || !strings.Contains(w.Body.String(), c.code) {
			t.Fatalf("%d %s -> %d %s", c.status, c.body, w.Code, w.Body.String())
		}
	}
}

func TestTTSEndpointConfigValidation(t *testing.T) {
	c := testConfig()
	c.RuntimeBaseURL, c.TTSAdminSecret = "http://10.10.0.2:8800", strings.Repeat("g", 32)
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.TTSAdminSecret = "short"
	if bad.validate() == nil {
		t.Fatal("short secret accepted")
	}
	bad = c
	bad.RuntimeBaseURL = ""
	if bad.validate() == nil {
		t.Fatal("secret without origin accepted")
	}
	bad = c
	bad.Production, bad.RuntimeBaseURL = true, "http://evil.example:8800"
	if bad.validate() == nil {
		t.Fatal("non-canonical origin accepted in production")
	}
}

func TestTTSEndpointWaitsLongerThanTheStreamCallsButStillTimesOut(t *testing.T) {
	old := ttsCallTimeout
	t.Cleanup(func() { ttsCallTimeout = old })
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		_, _ = w.Write([]byte(ttsState))
	}))
	t.Cleanup(slow.Close)
	c := testConfig()
	c.RuntimeBaseURL, c.TTSAdminSecret = slow.URL, strings.Repeat("g", 40)
	h := newHandler(c, &stubRepository{}, time.Now)
	tok := adminToken(t, c)
	ttsCallTimeout = 200 * time.Millisecond
	if w := liveCall(h, "GET", ttsEndpointPath, tok, ""); w.Code != 503 || !strings.Contains(w.Body.String(), "TTS_ENDPOINT_UNAVAILABLE") {
		t.Fatalf("a slow Runtime must end in 503: %d %s", w.Code, w.Body.String())
	}
	ttsCallTimeout = 2 * time.Second
	if w := liveCall(h, "GET", ttsEndpointPath, tok, ""); w.Code != 200 {
		t.Fatalf("a Runtime that answers inside the timeout must succeed: %d %s", w.Code, w.Body.String())
	}
}
