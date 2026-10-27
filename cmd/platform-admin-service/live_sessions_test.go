package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	liveTenant  = "2734ae9b-656b-4f77-85cc-9839124fc161"
	liveSession = "163a26e8-0000-4000-8000-000000000001"
)

type streamStub struct {
	srv      *httptest.Server
	status   int
	body     string
	gotPath  string
	gotBody  string
	gotToken string
	calls    int
}

func newStreamStub(t *testing.T, status int, body string) *streamStub {
	t.Helper()
	s := &streamStub{status: status, body: body}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		raw, _ := io.ReadAll(r.Body)
		s.gotPath, s.gotBody, s.gotToken = r.URL.Path, string(raw), r.Header.Get("X-Livento-Internal-Secret")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func liveHandler(t *testing.T, stub *streamStub) (http.Handler, *stubRepository, string) {
	t.Helper()
	c := testConfig()
	if stub != nil {
		c.StreamBaseURL, c.StreamSecret = stub.srv.URL, strings.Repeat("s", 40)
	}
	store := &stubRepository{}
	return newHandler(c, store, time.Now), store, adminToken(t, c)
}

func liveCall(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestLiveSessionsAreOffWithoutStreamConfig(t *testing.T) {
	h, _, tok := liveHandler(t, nil)
	if w := liveCall(h, "GET", liveSessionsPrefix, tok, ""); w.Code != 404 {
		t.Fatalf("%d", w.Code)
	}
}

func TestLiveSessionsListUnwrapsStreamAnswerAndAudits(t *testing.T) {
	stub := newStreamStub(t, 200, `{"success":true,"data":{"sessions":[{"id":"`+liveSession+`","tenant_id":"`+liveTenant+`","title":"Live thử","status":"live","created_at":"2026-10-27T01:00:00Z","updated_at":"2026-10-27T01:05:00Z"}]}}`)
	h, store, tok := liveHandler(t, stub)
	w := liveCall(h, "GET", liveSessionsPrefix, tok, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"title":"Live thử"`) || strings.Contains(w.Body.String(), `"success"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if stub.gotPath != "/internal/ai/admin/open-sessions" || stub.gotToken != strings.Repeat("s", 40) {
		t.Fatalf("%q", stub.gotPath)
	}
	if a := store.audits[len(store.audits)-1]; a.Route != "live-sessions" || a.Outcome != "allowed" {
		t.Fatalf("%+v", a)
	}
	if w := liveCall(h, "GET", liveSessionsPrefix+"?x=1", tok, ""); w.Code != 404 {
		t.Fatalf("query string must be refused: %d", w.Code)
	}
}

func TestLiveSessionForceEnd(t *testing.T) {
	stub := newStreamStub(t, 200, `{"success":true,"data":{"id":"`+liveSession+`","status":"ending"}}`)
	h, store, tok := liveHandler(t, stub)
	path := liveSessionsPrefix + "/" + strings.ToUpper(liveTenant) + "/" + liveSession + "/force-end"
	w := liveCall(h, "POST", path, tok, `{"reason":"Phiên bị treo sau live thử"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"ending"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if stub.gotPath != "/internal/ai/admin/sessions/"+liveTenant+"/"+liveSession+"/force-end" || !strings.Contains(stub.gotBody, "Phiên bị treo") {
		t.Fatalf("%q %q", stub.gotPath, stub.gotBody)
	}
	if a := store.audits[len(store.audits)-1]; a.Route != "session-commands" || a.Outcome != "allowed" {
		t.Fatalf("%+v", a)
	}
}

func TestLiveSessionForceEndRejectsBadInputBeforeCallingStream(t *testing.T) {
	stub := newStreamStub(t, 200, `{"data":{"id":"x"}}`)
	h, store, tok := liveHandler(t, stub)
	good := liveSessionsPrefix + "/" + liveTenant + "/" + liveSession + "/force-end"
	for name, c := range map[string]struct{ path, body string }{
		"short reason": {good, `{"reason":"x"}`},
		"no reason":    {good, `{}`},
		"extra field":  {good, `{"reason":"đủ dài rồi","force":true}`},
		"bad tenant":   {liveSessionsPrefix + "/nope/" + liveSession + "/force-end", `{"reason":"đủ dài rồi"}`},
		"bad session":  {liveSessionsPrefix + "/" + liveTenant + "/nope/force-end", `{"reason":"đủ dài rồi"}`},
	} {
		if w := liveCall(h, "POST", c.path, tok, c.body); w.Code != 400 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if a := store.audits[len(store.audits)-1]; a.Outcome != "invalid_request" {
			t.Fatalf("%s audit %+v", name, a)
		}
	}
	if stub.calls != 0 {
		t.Fatalf("stream was called %d times for invalid requests", stub.calls)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", good}, {"DELETE", good}, {"POST", liveSessionsPrefix}, {"POST", liveSessionsPrefix + "/" + liveTenant + "/" + liveSession + "/other"},
	} {
		if w := liveCall(h, c.method, c.path, tok, `{"reason":"đủ dài rồi"}`); w.Code != 404 {
			t.Fatalf("%s %s: %d", c.method, c.path, w.Code)
		}
	}
}

func TestLiveSessionForceEndMapsStreamAnswers(t *testing.T) {
	path := liveSessionsPrefix + "/" + liveTenant + "/" + liveSession + "/force-end"
	for status, want := range map[int]int{404: 404, 409: 409, 400: 400, 401: 503, 500: 503, 302: 503} {
		stub := newStreamStub(t, status, `{"error":"secret detail"}`)
		h, _, tok := liveHandler(t, stub)
		w := liveCall(h, "POST", path, tok, `{"reason":"đủ dài rồi"}`)
		if w.Code != want || strings.Contains(w.Body.String(), "secret detail") {
			t.Fatalf("stream %d -> %d %s", status, w.Code, w.Body.String())
		}
	}
	stub := newStreamStub(t, 200, `not json`)
	h, _, tok := liveHandler(t, stub)
	if w := liveCall(h, "POST", path, tok, `{"reason":"đủ dài rồi"}`); w.Code != 503 {
		t.Fatalf("garbled success must not look like success: %d", w.Code)
	}
}

func TestLiveSessionStillRunningIsNotReportedAsEnded(t *testing.T) {
	stub := newStreamStub(t, 409, `{"success":false,"error":{"code":"SESSION_STILL_RUNNING","message":"x"}}`)
	h, _, tok := liveHandler(t, stub)
	w := liveCall(h, "POST", liveSessionsPrefix+"/"+liveTenant+"/"+liveSession+"/force-end", tok, `{"reason":"đủ dài rồi"}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "LIVE_SESSION_STILL_RUNNING") || strings.Contains(w.Body.String(), "ALREADY_ENDED") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestUnknownEmailCostsAsMuchAsTheActiveHash(t *testing.T) {
	h, repo, _ := credHandler(t)
	high, _ := bcrypt.GenerateFromPassword([]byte("x"), bcrypt.MinCost+2)
	repo.hash, repo.version = string(high), 1
	active, _, err := h.(*handler).activeLoginHash(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dummy := h.(*handler).dummyFor(active)
	got, _ := bcrypt.Cost(dummy)
	if want, _ := bcrypt.Cost(active); got != want {
		t.Fatalf("dummy cost %d, active cost %d", got, want)
	}
}

func TestLiveSessionsNeedAnOperatorToken(t *testing.T) {
	stub := newStreamStub(t, 200, `{"data":{"sessions":[]}}`)
	h, _, _ := liveHandler(t, stub)
	if w := liveCall(h, "GET", liveSessionsPrefix, "", ""); w.Code == 200 || stub.calls != 0 {
		t.Fatalf("%d calls=%d", w.Code, stub.calls)
	}
}

func TestStreamConfigValidation(t *testing.T) {
	c := testConfig()
	c.StreamBaseURL, c.StreamSecret = "http://stream-service:8004", strings.Repeat("s", 32)
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.StreamSecret = "short"
	if bad.validate() == nil {
		t.Fatal("short secret accepted")
	}
	bad = c
	bad.StreamBaseURL = ""
	if bad.validate() == nil {
		t.Fatal("secret without origin accepted")
	}
	bad = c
	bad.Production, bad.StreamBaseURL = true, "http://evil.example:8004"
	bad.InternalServiceSecret = strings.Repeat("i", 40)
	if bad.validate() == nil {
		t.Fatal("non-canonical origin accepted in production")
	}
}
