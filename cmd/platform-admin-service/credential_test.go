package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// credRepo adds an in-memory credential store to the shared test repository.
type credRepo struct {
	*stubRepository
	hash              string
	version           int64
	loadErr, saveErr  error
	saves             int
	lastOperator      string
	conflictOnNextSet bool
}

func (c *credRepo) LoadCredential(context.Context) (string, int64, bool, error) {
	if c.loadErr != nil {
		return "", 0, false, c.loadErr
	}
	return c.hash, c.version, c.version > 0, nil
}

func (c *credRepo) SaveCredential(_ context.Context, hash string, expected int64, operator string) error {
	if c.saveErr != nil {
		return c.saveErr
	}
	if c.conflictOnNextSet || expected != c.version {
		c.conflictOnNextSet = false
		return errCredentialConflict
	}
	c.hash, c.version, c.lastOperator = hash, c.version+1, operator
	c.saves++
	return nil
}

func credHandler(t *testing.T) (http.Handler, *credRepo, string) {
	t.Helper()
	c := loginConfig(t)
	c.CredentialDSN = "credential-test"
	repo := &credRepo{stubRepository: &stubRepository{}}
	return newHandler(c, repo, time.Now), repo, adminToken(t, c)
}

func postPassword(h http.Handler, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", passwordPath, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

const (
	oldPassword = "correct horse battery"
	newPassword = "a brand new passphrase"
)

func TestChangePasswordThenLoginWithTheNewOne(t *testing.T) {
	h, repo, tok := credHandler(t)
	w := postPassword(h, tok, `{"current_password":"`+oldPassword+`","new_password":"`+newPassword+`"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"changed":true`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if repo.saves != 1 || repo.lastOperator != operatorSubject || repo.version != 1 {
		t.Fatalf("%+v", repo)
	}
	if strings.Contains(repo.hash, newPassword) || bcrypt.CompareHashAndPassword([]byte(repo.hash), []byte(newPassword)) != nil {
		t.Fatal("stored value must be a bcrypt hash of the new password")
	}
	if w := postLogin(h, `{"email":"admin@livento.test","password":"`+newPassword+`"}`); w.Code != 200 {
		t.Fatalf("new password rejected: %d", w.Code)
	}
	if w := postLogin(h, `{"email":"admin@livento.test","password":"`+oldPassword+`"}`); w.Code != 401 {
		t.Fatalf("old password must stop working: %d", w.Code)
	}
	if a := repo.audits[len(repo.audits)-1]; a.Route != "unknown" && a.Route != passwordRoute {
		t.Fatalf("%+v", a)
	}
	// And it can be changed again, now against the stored hash and version 1.
	again := postPassword(h, tok, `{"current_password":"`+newPassword+`","new_password":"yet another passphrase"}`)
	if again.Code != 200 || repo.version != 2 {
		t.Fatalf("%d %d", again.Code, repo.version)
	}
}

func TestChangePasswordRefusals(t *testing.T) {
	h, repo, tok := credHandler(t)
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"wrong current":  {`{"current_password":"nope nope nope","new_password":"` + newPassword + `"}`, 403},
		"too short":      {`{"current_password":"` + oldPassword + `","new_password":"short"}`, 400},
		"too long":       {`{"current_password":"` + oldPassword + `","new_password":"` + strings.Repeat("a", 73) + `"}`, 400},
		"same as old":    {`{"current_password":"` + oldPassword + `","new_password":"` + oldPassword + `"}`, 400},
		"one char":       {`{"current_password":"` + oldPassword + `","new_password":"aaaaaaaaaaaa"}`, 400},
		"is the email":   {`{"current_password":"` + oldPassword + `","new_password":"admin@livento.test"}`, 400},
		"missing fields": {`{}`, 400},
		"unknown field":  {`{"current_password":"` + oldPassword + `","new_password":"` + newPassword + `","x":1}`, 400},
	} {
		if w := postPassword(h, tok, c.body); w.Code != c.code || strings.Contains(w.Body.String(), newPassword) {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if repo.saves != 0 {
		t.Fatalf("a refused change wrote %d times", repo.saves)
	}
	if w := postLogin(h, `{"email":"admin@livento.test","password":"`+oldPassword+`"}`); w.Code != 200 {
		t.Fatalf("refusals must not lock the old password out: %d", w.Code)
	}
}

func TestChangePasswordConflictAndStoreOutage(t *testing.T) {
	h, repo, tok := credHandler(t)
	body := `{"current_password":"` + oldPassword + `","new_password":"` + newPassword + `"}`
	repo.conflictOnNextSet = true
	if w := postPassword(h, tok, body); w.Code != 409 {
		t.Fatalf("conflict: %d", w.Code)
	}
	repo.saveErr = errors.New("db down: secret detail")
	if w := postPassword(h, tok, body); w.Code != 503 || strings.Contains(w.Body.String(), "secret detail") {
		t.Fatalf("save outage: %d %s", w.Code, w.Body.String())
	}
	repo.saveErr, repo.loadErr = nil, errors.New("db down")
	if w := postPassword(h, tok, body); w.Code != 503 {
		t.Fatalf("load outage: %d", w.Code)
	}
	// Login fails closed while the store cannot be read, instead of falling back to the environment hash.
	if w := postLogin(h, `{"email":"admin@livento.test","password":"`+oldPassword+`"}`); w.Code != 503 || strings.Contains(w.Body.String(), "access_token") {
		t.Fatalf("login must fail closed: %d", w.Code)
	}
}

func TestChangePasswordIsOffAndOperatorOnly(t *testing.T) {
	c := loginConfig(t)
	off := newHandler(c, &credRepo{stubRepository: &stubRepository{}}, time.Now) // no CredentialDSN
	if w := postPassword(off, adminToken(t, c), `{}`); w.Code != 404 {
		t.Fatalf("off by default: %d", w.Code)
	}
	h, repo, _ := credHandler(t)
	other := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	c2 := loginConfig(t)
	c2.CredentialDSN = "x"
	c2.Subjects[other] = true
	h2 := newHandler(c2, repo, time.Now)
	w := postPassword(h2, subjectToken(t, c2, other), `{"current_password":"`+oldPassword+`","new_password":"`+newPassword+`"}`)
	if w.Code != 403 || repo.saves != 0 {
		t.Fatalf("another operator changed the login password: %d", w.Code)
	}
	_ = h
	if w := request(h, "GET", passwordPath, adminToken(t, loginConfig(t))); w.Code != 404 {
		t.Fatalf("GET must not be a route: %d", w.Code)
	}
}

func TestChangePasswordGuessingIsRateLimited(t *testing.T) {
	h, _, tok := credHandler(t)
	for i := 0; i < loginFailuresPerMinute; i++ {
		postPassword(h, tok, `{"current_password":"guess guess guess","new_password":"`+newPassword+`"}`)
	}
	if w := postPassword(h, tok, `{"current_password":"`+oldPassword+`","new_password":"`+newPassword+`"}`); w.Code != 429 {
		t.Fatalf("%d", w.Code)
	}
}

func TestCredentialConfigValidation(t *testing.T) {
	c := loginConfig(t)
	c.ReadDSN, c.AuditDSN, c.CredentialDSN = "r", "a", "c"
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.CredentialDSN = "r"
	if bad.validate() == nil {
		t.Fatal("shared DSN accepted")
	}
	bad = c
	bad.LoginEmail = ""
	if bad.validate() == nil {
		t.Fatal("credential store without a login accepted")
	}
}
