package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func loginConfig(t *testing.T) adminConfig {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("correct horse battery"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	c := testConfig()
	c.LoginEmail, c.LoginHash, c.LoginSubject = "admin@livento.test", string(hash), operatorSubject
	return c
}

func postLogin(h http.Handler, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", adminPrefix+"login", strings.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestPlatformAdminLogin(t *testing.T) {
	c := loginConfig(t)
	store := &stubRepository{}
	h := newHandler(c, store, time.Now)

	w := postLogin(h, `{"email":" Admin@Livento.test ","password":"correct horse battery"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "access_token") {
		t.Fatalf("login %d %s", w.Code, w.Body.String())
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &tok); err != nil {
		t.Fatal(err)
	}
	if got := request(h, "GET", adminPrefix+"dashboard", tok.AccessToken); got.Code != 200 {
		t.Fatalf("issued token rejected: %d", got.Code)
	}
	if a := store.audits[0]; a.Outcome != "allowed" || a.Subject != operatorSubject || a.Route != "unknown" {
		t.Fatalf("login audit %+v", a)
	}

	for _, body := range []string{
		`{"email":"admin@livento.test","password":"wrong"}`,
		`{"email":"other@livento.test","password":"correct horse battery"}`,
	} {
		if w := postLogin(h, body); w.Code != 401 || strings.Contains(w.Body.String(), "access_token") {
			t.Fatalf("bad login %d", w.Code)
		}
	}
	if w := postLogin(h, `{"email":"admin@livento.test","password":"x","extra":1}`); w.Code != 400 {
		t.Fatalf("unknown field %d", w.Code)
	}
}

func TestPlatformAdminLoginOffAndLockout(t *testing.T) {
	off := newHandler(testConfig(), &stubRepository{}, time.Now)
	if w := postLogin(off, `{"email":"a","password":"b"}`); w.Code != 404 {
		t.Fatalf("login must be off by default, got %d", w.Code)
	}
	h := newHandler(loginConfig(t), &stubRepository{}, time.Now)
	for i := 0; i < loginFailuresPerMinute; i++ {
		postLogin(h, `{"email":"admin@livento.test","password":"nope"}`)
	}
	if w := postLogin(h, `{"email":"admin@livento.test","password":"correct horse battery"}`); w.Code != 429 {
		t.Fatalf("lockout %d", w.Code)
	}
	r := httptest.NewRequest("GET", adminPrefix+"login", nil)
	w := httptest.NewRecorder()
	newHandler(loginConfig(t), &stubRepository{}, time.Now).ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatalf("GET login %d", w.Code)
	}
}

func TestPlatformAdminLoginConfigValidation(t *testing.T) {
	c := loginConfig(t)
	c.ReadDSN, c.AuditDSN = "r", "a"
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.LoginHash = "not-a-bcrypt-hash"
	if bad.validate() == nil {
		t.Fatal("bad hash accepted")
	}
	bad = c
	bad.LoginSubject = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	if bad.validate() == nil {
		t.Fatal("non-allowlisted login subject accepted")
	}
}

func TestPlatformAdminLoginHardening(t *testing.T) {
	c := loginConfig(t)
	store := &stubRepository{}
	h := newHandler(c, store, time.Now)
	if w := postLogin(h, `{"email":"admin@livento.test","password":"correct horse battery"} {}`); w.Code != 400 {
		t.Fatalf("trailing data accepted: %d", w.Code)
	}
	if n := len(store.audits); n != 1 || store.audits[0].Outcome != "invalid_request" {
		t.Fatalf("malformed login not audited: %+v", store.audits)
	}
	// A successful login must give its slot back: 20 good logins in a row all pass.
	for i := 0; i < 2*loginFailuresPerMinute; i++ {
		if w := postLogin(h, `{"email":"admin@livento.test","password":"correct horse battery"}`); w.Code != 200 {
			t.Fatalf("login %d got %d", i, w.Code)
		}
	}
	// Malformed salt passes bcrypt.Cost but must fail startup validation.
	bad := c
	bad.ReadDSN, bad.AuditDSN = "r", "a"
	bad.LoginHash = c.LoginHash[:10] + "!" + c.LoginHash[11:]
	if bad.validate() == nil {
		t.Fatal("malformed bcrypt salt accepted")
	}
}
