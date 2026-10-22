package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/livento/livento/pkg/middleware"
)

// memorySessions is a test double with the same contract as the PostgreSQL
// session table; the durable implementation is proven in session_postgres_test.go.
type memorySessions struct {
	mu                         sync.Mutex
	rows                       map[string]*memorySession
	err                        error
	registers, lookups, revoke int
}
type memorySession struct {
	s       adminSession
	revoked bool
}

func newMemorySessions() *memorySessions { return &memorySessions{rows: map[string]*memorySession{}} }

func (m *memorySessions) RegisterSession(_ context.Context, s adminSession, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.registers++
	if m.err != nil {
		return m.err
	}
	if _, ok := m.rows[s.JTI]; ok {
		return errors.New("duplicate session")
	}
	m.rows[s.JTI] = &memorySession{s: s}
	return nil
}
func (m *memorySessions) ActiveSession(_ context.Context, jti, subject string, now time.Time) (adminSession, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lookups++
	if m.err != nil {
		return adminSession{}, false, m.err
	}
	r, ok := m.rows[jti]
	if !ok || r.revoked || r.s.Subject != subject || !r.s.ExpiresAt.After(now) {
		return adminSession{}, false, nil
	}
	return r.s, true, nil
}
func (m *memorySessions) RevokeSession(_ context.Context, jti, subject string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.revoke++
	if m.err != nil {
		return m.err
	}
	if r, ok := m.rows[jti]; ok && r.s.Subject == subject {
		r.revoked = true
	}
	return nil
}

// Every repository stub shares one registry so existing handler tests keep
// exercising the real session check with tokens minted by adminToken.
var testSessions = newMemorySessions()

// pgTestSessions is set by testPGRepo so tokens used against a real
// pgRepository are registered in the real session table too.
var pgTestSessions sessionStore

func (s *stubRepository) RegisterSession(ctx context.Context, a adminSession, now time.Time) error {
	return testSessions.RegisterSession(ctx, a, now)
}
func (s *stubRepository) ActiveSession(ctx context.Context, jti, subject string, now time.Time) (adminSession, bool, error) {
	return testSessions.ActiveSession(ctx, jti, subject, now)
}
func (s *stubRepository) RevokeSession(ctx context.Context, jti, subject string, now time.Time) error {
	return testSessions.RevokeSession(ctx, jti, subject, now)
}

func subjectToken(t *testing.T, c adminConfig, subject string) string {
	t.Helper()
	token, s, err := issueSessionToken(c, subject, 5*time.Minute, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := testSessions.RegisterSession(context.Background(), s, time.Now()); err != nil {
		t.Fatal(err)
	}
	if pgTestSessions != nil {
		if err := pgTestSessions.RegisterSession(context.Background(), s, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return token
}

func sessionRequest(h http.Handler, method, path, token string) *httptest.ResponseRecorder {
	return request(h, method, path, token)
}

func jtiOf(t *testing.T, token string) string {
	t.Helper()
	claims := &middleware.Claims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, claims); err != nil {
		t.Fatal(err)
	}
	return claims.ID
}

func TestSessionTokenCarriesRegisteredJTI(t *testing.T) {
	c := testConfig()
	now := time.Now().UTC()
	token, s, err := issueSessionToken(c, operatorSubject, 5*time.Minute, now)
	if err != nil {
		t.Fatal(err)
	}
	id, err := uuid.Parse(jtiOf(t, token))
	if err != nil || id.String() != s.JTI || s.Subject != operatorSubject || !s.ExpiresAt.Equal(now.Truncate(time.Second).Add(5*time.Minute)) {
		t.Fatalf("token jti must equal registered session: %+v %v", s, err)
	}
	other, _, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, now)
	if jtiOf(t, other) == s.JTI {
		t.Fatal("jti must be unique per token")
	}
}

func TestSessionLoginRegistersBeforeReturningToken(t *testing.T) {
	c := loginConfig(t)
	sessions := newMemorySessions()
	store := &stubRepository{}
	h := newHandler(c, store, time.Now, withSessions(sessions))
	w := postLogin(h, `{"email":"admin@livento.test","password":"correct horse battery"}`)
	if w.Code != 200 {
		t.Fatalf("login %d %s", w.Code, w.Body.String())
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if _, ok := sessions.rows[jtiOf(t, out.AccessToken)]; !ok || sessions.registers != 1 {
		t.Fatal("login must register the token jti in the shared store")
	}
	sessions.err = errors.New("store down")
	w = postLogin(h, `{"email":"admin@livento.test","password":"correct horse battery"}`)
	if w.Code != 503 || strings.Contains(w.Body.String(), "access_token") || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_SESSION_UNAVAILABLE") {
		t.Fatalf("login must fail closed without a registered session: %d %s", w.Code, w.Body.String())
	}
}

func TestSessionLogoutRevokesAcrossInstances(t *testing.T) {
	c := testConfig()
	shared := newMemorySessions()
	repoA, repoB := &stubRepository{}, &stubRepository{}
	a := newHandler(c, repoA, time.Now, withSessions(shared))
	b := newHandler(c, repoB, time.Now, withSessions(shared))
	token, s, err := issueSessionToken(c, operatorSubject, 5*time.Minute, time.Now().UTC())
	if err != nil || shared.RegisterSession(context.Background(), s, time.Now()) != nil {
		t.Fatal(err)
	}
	if w := sessionRequest(a, "GET", adminPrefix+"dashboard", token); w.Code != 200 {
		t.Fatalf("active session rejected: %d", w.Code)
	}
	if w := sessionRequest(b, "POST", adminPrefix+"logout", token); w.Code != 204 || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("logout: %d %q", w.Code, w.Body.String())
	}
	readsBefore := repoA.reads
	w := sessionRequest(a, "GET", adminPrefix+"dashboard", token)
	if w.Code != 401 || repoA.reads != readsBefore || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_FORBIDDEN") {
		t.Fatalf("revoked session must be rejected on another instance before any read: %d reads=%d", w.Code, repoA.reads-readsBefore)
	}
	if last := repoA.audits[len(repoA.audits)-1]; last.Outcome != "denied" || last.Subject != operatorSubject || last.Route != "dashboard" {
		t.Fatalf("revoked use must be audited as denied: %+v", last)
	}
	for i := 0; i < 2; i++ {
		if w := sessionRequest(a, "POST", adminPrefix+"logout", token); w.Code != 204 {
			t.Fatalf("repeated logout must stay 204: %d", w.Code)
		}
	}
	var logouts int
	for _, r := range append(repoA.audits, repoB.audits...) {
		if r.Route == "logout" {
			logouts++
			if r.Outcome != "allowed" || r.Subject != operatorSubject || r.Query != nil {
				t.Fatalf("logout audit %+v", r)
			}
		}
	}
	if logouts != 3 {
		t.Fatalf("every logout attempt is audited: %d", logouts)
	}
}

func TestSessionLogoutDoesNotLeakSessionExistence(t *testing.T) {
	c := testConfig()
	sessions := newMemorySessions()
	h := newHandler(c, &stubRepository{}, time.Now, withSessions(sessions))
	unknown, _, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, time.Now().UTC())
	known, s, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, time.Now().UTC())
	_ = sessions.RegisterSession(context.Background(), s, time.Now())
	a := sessionRequest(h, "POST", adminPrefix+"logout", unknown)
	b := sessionRequest(h, "POST", adminPrefix+"logout", known)
	if a.Code != 204 || b.Code != 204 || a.Body.String() != b.Body.String() {
		t.Fatalf("unknown and active sessions must be indistinguishable: %d/%d", a.Code, b.Code)
	}
	// An expired but authentic token can still end its (already dead) session.
	past := time.Now().UTC().Add(-time.Hour)
	expired, es, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, past)
	_ = sessions.RegisterSession(context.Background(), es, past)
	if w := sessionRequest(h, "POST", adminPrefix+"logout", expired); w.Code != 204 {
		t.Fatalf("expired authentic token logout: %d", w.Code)
	}
	if w := sessionRequest(h, "GET", adminPrefix+"dashboard", expired); w.Code != 401 {
		t.Fatalf("expired token must not read: %d", w.Code)
	}
}

func TestSessionLogoutRejectsUnauthenticTokens(t *testing.T) {
	c := testConfig()
	sessions := newMemorySessions()
	token, s, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, time.Now().UTC())
	_ = sessions.RegisterSession(context.Background(), s, time.Now())
	forged := token[:strings.LastIndex(token, ".")+1] + "AAAA"
	wrongIss := c
	wrongIss.Issuer = "other-issuer"
	wrongAud := c
	wrongAud.Audience = "other-audience"
	issTok, _, _ := issueSessionToken(wrongIss, operatorSubject, 5*time.Minute, time.Now().UTC())
	audTok, _, _ := issueSessionToken(wrongAud, operatorSubject, 5*time.Minute, time.Now().UTC())
	// Logout relaxes expiry for idempotency, but must retain not-before checks.
	futureClaims := &middleware.Claims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, futureClaims); err != nil {
		t.Fatal(err)
	}
	futureClaims.NotBefore = jwt.NewNumericDate(time.Now().UTC().Add(time.Minute))
	futureToken, err := jwt.NewWithClaims(jwt.SigningMethodHS256, futureClaims).SignedString([]byte(c.Secret))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		token string
		code  int
	}{
		"forged": {forged, 401}, "wrong-issuer": {issTok, 401}, "wrong-audience": {audTok, 401},
		"merchant": {merchantToken(t, c, "owner"), 403}, "missing": {"", 401},
		"not-yet-valid": {futureToken, 403},
	} {
		t.Run(name, func(t *testing.T) {
			repo := &stubRepository{}
			h := newHandler(c, repo, time.Now, withSessions(sessions))
			w := sessionRequest(h, "POST", adminPrefix+"logout", tc.token)
			if w.Code != tc.code || sessions.rows[s.JTI].revoked {
				t.Fatalf("got %d want %d (revoked=%v)", w.Code, tc.code, sessions.rows[s.JTI].revoked)
			}
			if len(repo.audits) != 1 || repo.audits[0].Outcome != "denied" || repo.audits[0].Route != "logout" {
				t.Fatalf("denied logout audit: %+v", repo.audits)
			}
		})
	}
	h := newHandler(c, &stubRepository{}, time.Now, withSessions(sessions))
	if w := sessionRequest(h, "GET", adminPrefix+"logout", token); w.Code != 404 || sessions.rows[s.JTI].revoked {
		t.Fatalf("logout is POST only: %d", w.Code)
	}
	if w := sessionRequest(h, "GET", adminPrefix+"dashboard", token); w.Code != 200 {
		t.Fatalf("rejected logouts must not revoke the real session: %d", w.Code)
	}
}

func TestSessionUnknownRevokedAndMissingJTIFailClosed(t *testing.T) {
	c := testConfig()
	sessions := newMemorySessions()
	repo := &stubRepository{}
	h := newHandler(c, repo, time.Now, withSessions(sessions))
	unknown, _, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, time.Now().UTC())
	revoked, s, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, time.Now().UTC())
	_ = sessions.RegisterSession(context.Background(), s, time.Now())
	_ = sessions.RevokeSession(context.Background(), s.JTI, operatorSubject, time.Now())
	now := time.Now()
	legacy, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: operatorSubject, Issuer: c.Issuer, Audience: jwt.ClaimStrings{c.Audience},
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute))}, UserID: operatorSubject, TokenType: "platform_admin", Role: "platform_admin"}).SignedString([]byte(c.Secret))
	var bodies []string
	for _, token := range []string{unknown, revoked, legacy} {
		w := sessionRequest(h, "GET", adminPrefix+"overview", token)
		if w.Code != 401 {
			t.Fatalf("session must be active: %d", w.Code)
		}
		bodies = append(bodies, w.Body.String())
	}
	if bodies[0] != bodies[1] || bodies[1] != bodies[2] || repo.reads != 0 {
		t.Fatalf("unknown/revoked/legacy must be indistinguishable and read nothing: %v reads=%d", bodies, repo.reads)
	}
	for _, a := range repo.audits {
		if a.Outcome != "denied" || a.Subject != operatorSubject {
			t.Fatalf("session denial audit %+v", a)
		}
	}
}

func TestSessionStoreUnavailableFailsClosed(t *testing.T) {
	c := testConfig()
	sessions := newMemorySessions()
	token, s, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, time.Now().UTC())
	_ = sessions.RegisterSession(context.Background(), s, time.Now())
	sessions.err = errors.New("connection refused")
	repo := &stubRepository{}
	h := newHandler(c, repo, time.Now, withSessions(sessions))
	for _, path := range []string{"dashboard", "me", "users", "fx"} {
		w := sessionRequest(h, "GET", adminPrefix+path, token)
		if w.Code != 503 || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_SESSION_UNAVAILABLE") || repo.reads != 0 {
			t.Fatalf("%s: store outage must fail closed: %d %s", path, w.Code, w.Body.String())
		}
	}
	if w := sessionRequest(h, "POST", adminPrefix+"logout", token); w.Code != 503 || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_SESSION_UNAVAILABLE") {
		t.Fatalf("logout must not claim success when revocation was not durable: %d", w.Code)
	}
	// A repository without a session store can never authenticate a read.
	none := newHandler(c, sessionlessRepo{&stubRepository{}}, time.Now)
	if w := sessionRequest(none, "GET", adminPrefix+"dashboard", token); w.Code != 503 {
		t.Fatalf("missing session store must fail closed: %d", w.Code)
	}
}

// sessionlessRepo hides the stub's session methods.
type sessionlessRepo struct{ repository }

func TestSessionInFlightReadCompletesButNextIsRejected(t *testing.T) {
	c := testConfig()
	sessions := newMemorySessions()
	token, s, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, time.Now().UTC())
	_ = sessions.RegisterSession(context.Background(), s, time.Now())
	gate := make(chan struct{})
	entered := make(chan struct{})
	repo := &blockingRepo{stubRepository: &stubRepository{}, entered: entered, gate: gate}
	h := newHandler(c, repo, time.Now, withSessions(sessions))
	done := make(chan int)
	go func() { done <- sessionRequest(h, "GET", adminPrefix+"overview", token).Code }()
	<-entered
	if w := sessionRequest(h, "POST", adminPrefix+"logout", token); w.Code != 204 {
		t.Fatalf("logout during read: %d", w.Code)
	}
	close(gate)
	if code := <-done; code != 200 {
		t.Fatalf("a read authorized before logout completes: %d", code)
	}
	if w := sessionRequest(h, "GET", adminPrefix+"overview", token); w.Code != 401 {
		t.Fatalf("next read after logout: %d", w.Code)
	}
}

type blockingRepo struct {
	*stubRepository
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func (b *blockingRepo) AdminOverview(c context.Context, q businessQuery) (AdminOverviewResult, error) {
	b.once.Do(func() { close(b.entered); <-b.gate })
	return b.stubRepository.AdminOverview(c, q)
}

func TestMeReturnsTruthfulSafeIdentity(t *testing.T) {
	c := testConfig()
	sessions := newMemorySessions()
	now := time.Now().UTC().Truncate(time.Second)
	token, s, _ := issueSessionToken(c, operatorSubject, 5*time.Minute, now)
	_ = sessions.RegisterSession(context.Background(), s, now)
	repo := &stubRepository{}
	h := newHandler(c, repo, func() time.Time { return now }, withSessions(sessions))
	w := sessionRequest(h, "GET", adminPrefix+"me", token)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("me: %d %s", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	session, _ := got["session"].(map[string]any)
	if got["subject"] != operatorSubject || got["display_name"] != "Platform administrator" || got["display_name_source"] != "role_fallback" ||
		got["avatar_url"] != nil || got["role"] != "platform_admin" || session["expires_at"] != s.ExpiresAt.Format(time.RFC3339) || session["issued_at"] != s.IssuedAt.Format(time.RFC3339) {
		t.Fatalf("fallback identity must be explicit, not invented: %s", w.Body.String())
	}
	scopes, _ := got["scopes"].([]any)
	if len(scopes) != 2 || scopes[0] != "analytics:read" || scopes[1] != "contacts:read" {
		t.Fatalf("scopes: %v", got["scopes"])
	}
	for _, forbidden := range []string{token, s.JTI, c.Secret, "email", "password", "hash", "jti", "access_token"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Fatalf("me leaked %q", forbidden)
		}
	}
	if len(repo.audits) != 1 || repo.audits[0].Route != "me" || repo.audits[0].Outcome != "allowed" {
		t.Fatalf("me audit %+v", repo.audits)
	}

	c.Profiles = map[string]adminProfile{operatorSubject: {DisplayName: "Ops Lead", AvatarURL: "https://cdn.livento.test/a.png"}}
	c.ContactSubjects = nil
	h = newHandler(c, &stubRepository{}, func() time.Time { return now }, withSessions(sessions))
	w = sessionRequest(h, "GET", adminPrefix+"me", token)
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	scopes, _ = got["scopes"].([]any)
	if got["display_name"] != "Ops Lead" || got["display_name_source"] != "configured" || got["avatar_url"] != "https://cdn.livento.test/a.png" || len(scopes) != 1 {
		t.Fatalf("configured identity: %s", w.Body.String())
	}
}

func TestProfileConfigValidation(t *testing.T) {
	for name, raw := range map[string]string{
		"unknown-subject": `{"cccccccc-cccc-4ccc-8ccc-cccccccccccc":{"display_name":"X"}}`,
		"http-avatar":     `{"` + operatorSubject + `":{"display_name":"X","avatar_url":"http://x.test/a.png"}}`,
		"control-char":    `{"` + operatorSubject + `":{"display_name":"X\u0007"}}`,
		"too-long":        `{"` + operatorSubject + `":{"display_name":"` + strings.Repeat("x", 81) + `"}}`,
		"unknown-field":   `{"` + operatorSubject + `":{"display_name":"X","email":"a@b.c"}}`,
		"userinfo-avatar": `{"` + operatorSubject + `":{"display_name":"X","avatar_url":"https://u:p@x.test/a.png"}}`,
		"malformed":       `{`,
	} {
		t.Run(name, func(t *testing.T) {
			c := testConfig()
			if _, err := parseProfiles(raw, c.Subjects); err == nil {
				t.Fatal("invalid profile config accepted")
			}
		})
	}
	c := testConfig()
	p, err := parseProfiles(`{"`+operatorSubject+`":{"display_name":" Ops Lead ","avatar_url":"https://cdn.livento.test/a.png"}}`, c.Subjects)
	if err != nil || p[operatorSubject].DisplayName != "Ops Lead" {
		t.Fatalf("valid profile: %+v %v", p, err)
	}
	if p, err := parseProfiles("", c.Subjects); err != nil || len(p) != 0 {
		t.Fatal("absent profile config is valid and empty")
	}
}

func TestContactScopeDenyByDefault(t *testing.T) {
	c := testConfig()
	c.ContactSubjects = nil
	for _, route := range []string{"users", "feedback", "survey-contacts"} {
		t.Run(route, func(t *testing.T) {
			repo := &stubRepository{}
			h := newHandler(c, repo, time.Now, withSessions(testSessions))
			w := sessionRequest(h, "GET", adminPrefix+route, adminToken(t, c))
			if w.Code != 403 || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_INSUFFICIENT_SCOPE") || repo.reads != 0 {
				t.Fatalf("contact route without contacts:read: %d %s reads=%d", w.Code, w.Body.String(), repo.reads)
			}
			want := map[string]string{"users": "users", "feedback": "feedback-list", "survey-contacts": "survey-contacts"}[route]
			if len(repo.audits) != 1 || repo.audits[0].Outcome != "denied" || repo.audits[0].Route != want || repo.audits[0].Subject != operatorSubject {
				t.Fatalf("scope denial audit %+v", repo.audits)
			}
			repo.auditErr = errors.New("audit down")
			if w := sessionRequest(h, "GET", adminPrefix+route, adminToken(t, c)); w.Code != 503 {
				t.Fatalf("scope denial must fail closed without durable audit: %d", w.Code)
			}
		})
	}
	for _, route := range []string{"dashboard", "overview", "revenue", "merchants", "audit-security", "data-quality", "feedback/summary", "me", "fx"} {
		repo := &stubRepository{}
		h := newHandler(c, repo, time.Now, withSessions(testSessions))
		if w := sessionRequest(h, "GET", adminPrefix+route, adminToken(t, c)); w.Code == 403 {
			t.Fatalf("general route %s must not need contacts:read: %s", route, w.Body.String())
		}
	}
	c.ContactSubjects = map[string]bool{operatorSubject: true}
	repo := &stubRepository{}
	if w := sessionRequest(newHandler(c, repo, time.Now, withSessions(testSessions)), "GET", adminPrefix+"users", adminToken(t, c)); w.Code != 200 {
		t.Fatalf("explicitly allowlisted contact operator: %d", w.Code)
	}
}

func TestContactSubjectsMustBeOperators(t *testing.T) {
	c := testConfig()
	c.AuditDSN, c.ReadDSN = "a", "b"
	c.ContactSubjects = map[string]bool{"cccccccc-cccc-4ccc-8ccc-cccccccccccc": true}
	if err := c.validate(); err == nil {
		t.Fatal("contact scope for a non-operator subject must be rejected")
	}
	c.ContactSubjects = map[string]bool{operatorSubject: true}
	if err := c.validate(); err != nil {
		t.Fatal(err)
	}
}
