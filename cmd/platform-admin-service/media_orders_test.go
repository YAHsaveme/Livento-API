package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type ownerStub struct {
	srv                                  *httptest.Server
	status                               int
	body                                 string
	method, path, query, gotBody, secret string
	auth                                 string
	calls                                int
	onCall                               func()
}

func newOwnerStub(t *testing.T, status int, body string) *ownerStub {
	t.Helper()
	s := &ownerStub{status: status, body: body}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		if s.onCall != nil {
			s.onCall()
		}
		raw, _ := io.ReadAll(r.Body)
		s.method, s.path, s.query, s.gotBody = r.Method, r.URL.Path, r.URL.RawQuery, string(raw)
		s.secret, s.auth = r.Header.Get("X-Livento-Internal-Secret"), r.Header.Get("Authorization")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

const mediaOrderID = "11111111-1111-4111-8111-111111111111"

func mediaHandler(t *testing.T, stub *ownerStub, granted bool) (http.Handler, *stubRepository, string) {
	t.Helper()
	c := testConfig()
	c.CustomerBaseURL, c.InternalServiceSecret = stub.srv.URL, strings.Repeat("s", 40)
	if granted {
		c.MediaOrderSubjects = map[string]bool{operatorSubject: true}
	}
	store := &stubRepository{}
	return newHandler(c, store, time.Now), store, adminToken(t, c)
}

func TestMediaOrdersProxyForwardsReadAndAuditsBeforeForwarding(t *testing.T) {
	stub := newOwnerStub(t, 200, `{"success":true,"data":{"orders":[]}}`)
	h, store, tok := mediaHandler(t, stub, true)
	w := liveCall(h, "GET", mediaOrdersPrefix+"?status=new&limit=5", tok, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"orders"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if stub.method != "GET" || stub.path != "/internal/v1/admin/media-orders/" || stub.query != "status=new&limit=5" ||
		stub.secret != strings.Repeat("s", 40) || !strings.HasPrefix(stub.auth, "Bearer ") {
		t.Fatalf("%+v", stub)
	}
	if a := store.audits[len(store.audits)-1]; a.Route != "media-orders" || a.Outcome != "allowed" {
		t.Fatalf("%+v", a)
	}
}

func TestMediaOrdersProxyForwardsCommandsAndRelaysOwnerErrors(t *testing.T) {
	stub := newOwnerStub(t, 409, `{"success":false,"error":{"code":"ORDER_ALREADY_CLAIMED","message":"x"}}`)
	h, store, tok := mediaHandler(t, stub, true)
	w := liveCall(h, "POST", mediaOrdersPrefix+"/"+mediaOrderID+"/claim", tok, "")
	if w.Code != 409 || !strings.Contains(w.Body.String(), "ORDER_ALREADY_CLAIMED") || stub.path != "/internal/v1/admin/media-orders/"+mediaOrderID+"/claim" {
		t.Fatalf("%d %s %+v", w.Code, w.Body.String(), stub)
	}
	if a := store.audits[len(store.audits)-1]; a.Route != "media-order-commands" || a.Outcome != "allowed" {
		t.Fatalf("%+v", a)
	}
	stub.status, stub.body = 200, `{"success":true}`
	if w = liveCall(h, "POST", mediaOrdersPrefix+"/"+mediaOrderID+"/refund", tok, `{"reason":"không làm được"}`); w.Code != 200 || !strings.Contains(stub.gotBody, "không làm được") {
		t.Fatalf("%d %s", w.Code, stub.gotBody)
	}
	stub.status = 500
	if w = liveCall(h, "GET", mediaOrdersPrefix+"/"+mediaOrderID, tok, ""); w.Code != 503 {
		t.Fatalf("an owner failure is a 503, got %d", w.Code)
	}
}

func TestMediaOrdersProxyNeedsTheTeamGrantAndKnownRoutes(t *testing.T) {
	stub := newOwnerStub(t, 200, `{}`)
	h, store, tok := mediaHandler(t, stub, false)
	if w := liveCall(h, "GET", mediaOrdersPrefix, tok, ""); w.Code != 403 {
		t.Fatalf("without the grant: %d", w.Code)
	}
	if a := store.audits[len(store.audits)-1]; a.Outcome != "denied" || stub.calls != 0 {
		t.Fatalf("%+v calls=%d", a, stub.calls)
	}
	h, _, tok = mediaHandler(t, stub, true)
	for _, c := range []struct{ method, path string }{
		{"GET", mediaOrdersPrefix + "/not-a-uuid"},
		{"POST", mediaOrdersPrefix + "/" + mediaOrderID + "/explode"},
		{"DELETE", mediaOrdersPrefix + "/" + mediaOrderID},
		{"GET", mediaOrdersPrefix + "/" + mediaOrderID + "?x=1"},
		{"POST", mediaOrdersPrefix},
	} {
		if w := liveCall(h, c.method, c.path, tok, ""); w.Code != 404 {
			t.Errorf("%s %s: %d", c.method, c.path, w.Code)
		}
	}
	if stub.calls != 0 {
		t.Fatal("nothing unknown may reach the owner")
	}
}

func TestMediaOrdersProxyDownloadPathIsAllowed(t *testing.T) {
	stub := newOwnerStub(t, 200, `{"success":true,"data":{"url":"https://s3.test/x"}}`)
	h, _, tok := mediaHandler(t, stub, true)
	p := mediaOrdersPrefix + "/" + mediaOrderID + "/files/" + mediaOrderID + "/download"
	if w := liveCall(h, "GET", p, tok, ""); w.Code != 200 || stub.path != "/internal/v1/admin/media-orders/"+mediaOrderID+"/files/"+mediaOrderID+"/download" {
		t.Fatalf("%d %s", w.Code, stub.path)
	}
}

// Every documented team operation is a path/method the proxy accepts, and the access-log route matches the verb.
func TestMediaOrdersDocumentedOperationsAreServed(t *testing.T) {
	doc := adminAPIDocument(t, "../../docs/openapi/platform-admin-media-orders.openapi.yaml")
	paths := doc.at(t, "paths")
	n := 0
	for path, item := range paths.value {
		for method := range item.(map[string]any) {
			m := strings.ToUpper(method)
			concrete := strings.NewReplacer("{orderID}", mediaOrderID, "{fileID}", mediaOrderID).Replace(path)
			if _, ok := mediaOrdersTarget(concrete, m); !ok {
				t.Errorf("%s %s is documented but not served", m, path)
			}
			want := mediaOrdersCmdRoute
			if m == "GET" {
				want = mediaOrdersReadRoute
			}
			if mediaOrdersRouteOf(concrete, m) != want {
				t.Errorf("%s %s: wrong access-log route", m, path)
			}
			n++
		}
	}
	if n != 12 {
		t.Fatalf("expected 12 documented operations, got %d", n)
	}
}

// The access-log row must already exist when the owner sees the request (fail closed: no row, no forward).
func TestMediaOrdersAuditRowIsWrittenBeforeForwarding(t *testing.T) {
	stub := newOwnerStub(t, 200, `{"success":true}`)
	h, store, tok := mediaHandler(t, stub, true)
	var auditedAtForward string
	stub.onCall = func() {
		if n := len(store.audits); n > 0 {
			auditedAtForward = store.audits[n-1].Route + "/" + store.audits[n-1].Outcome
		}
	}
	if w := liveCall(h, "POST", mediaOrdersPrefix+"/"+mediaOrderID+"/claim", tok, ""); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	if auditedAtForward != "media-order-commands/allowed" {
		t.Fatalf("the owner was called before the audit row existed: %q", auditedAtForward)
	}
}

func TestMediaOrdersAuditFailureStopsTheForward(t *testing.T) {
	stub := newOwnerStub(t, 200, `{"success":true}`)
	h, store, tok := mediaHandler(t, stub, true)
	store.auditErr = errors.New("audit database down")
	if w := liveCall(h, "POST", mediaOrdersPrefix+"/"+mediaOrderID+"/refund", tok, `{"reason":"x"}`); w.Code != 503 || stub.calls != 0 {
		t.Fatalf("no audit row, no forward: %d calls=%d", w.Code, stub.calls)
	}
}

// Internal notes (plan 2.5): GET is a logged read, POST a logged command; both need the team grant and only the notes suffix.
func TestMediaOrderNotesProxy(t *testing.T) {
	stub := newOwnerStub(t, 201, `{"success":true,"data":{"id":1,"author":"op","text":"x","created_at":"2026-11-09T00:00:00Z"}}`)
	h, store, tok := mediaHandler(t, stub, true)
	p := mediaOrdersPrefix + "/" + mediaOrderID + "/notes"
	if w := liveCall(h, "POST", p, tok, `{"text":"x"}`); w.Code != 201 || stub.method != "POST" || stub.path != "/internal/v1/admin/media-orders/"+mediaOrderID+"/notes" || !strings.Contains(stub.gotBody, `"text":"x"`) {
		t.Fatalf("%d %+v", w.Code, stub)
	}
	if a := store.audits[len(store.audits)-1]; a.Route != "media-order-commands" || a.Outcome != "allowed" {
		t.Fatalf("%+v", a)
	}
	stub.status, stub.body = 200, `{"success":true,"data":{"notes":[]}}`
	if w := liveCall(h, "GET", p, tok, ""); w.Code != 200 || stub.method != "GET" {
		t.Fatalf("%d %+v", w.Code, stub)
	}
	if a := store.audits[len(store.audits)-1]; a.Route != "media-orders" || a.Outcome != "allowed" {
		t.Fatalf("%+v", a)
	}
	calls := stub.calls
	for _, c := range []struct{ method, path string }{{"DELETE", p}, {"PATCH", p}, {"GET", p + "?x=1"}, {"POST", p + "/1"}} {
		if w := liveCall(h, c.method, c.path, tok, "{}"); w.Code != 404 {
			t.Errorf("%s %s: %d", c.method, c.path, w.Code)
		}
	}
	if stub.calls != calls {
		t.Fatal("a malformed notes request must not reach the owner")
	}
}

func TestMediaOrderNotesNeedTheTeamGrant(t *testing.T) {
	stub := newOwnerStub(t, 201, `{}`)
	h, store, tok := mediaHandler(t, stub, false)
	p := mediaOrdersPrefix + "/" + mediaOrderID + "/notes"
	for _, m := range []string{"GET", "POST"} {
		if w := liveCall(h, m, p, tok, `{"text":"x"}`); w.Code != 403 {
			t.Errorf("%s without the grant: %d", m, w.Code)
		}
		if a := store.audits[len(store.audits)-1]; a.Outcome != "denied" {
			t.Errorf("%s: %+v", m, a)
		}
	}
	if stub.calls != 0 {
		t.Fatal("a denied operator must not reach the owner")
	}
}
