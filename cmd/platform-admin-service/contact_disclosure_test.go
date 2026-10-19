package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/middleware"
)

const (
	revealCustomer = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	revealEmail    = "alice.nguyen@example-mail.test"
	revealPhone    = "+84901234567"
	revealCase     = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
)

// contactStub is a repository with an instrumented contact store. Every call is
// appended to one ordered log so tests can prove audit-before-read/return.
type contactStub struct {
	*stubRepository
	mu          sync.Mutex
	log         []string
	disclosures []contactDisclosureAudit
	contactRead int
	auditErrAt  string // disclosure outcome whose write fails
	readErr     error
	missing     bool
}

func newContactStub() *contactStub { return &contactStub{stubRepository: &stubRepository{}} }

func (s *contactStub) Audit(ctx context.Context, a auditRecord) error {
	s.mu.Lock()
	s.log = append(s.log, "audit:"+a.Route+":"+a.Outcome)
	s.mu.Unlock()
	return s.stubRepository.Audit(ctx, a)
}
func (s *contactStub) AuditContactDisclosure(_ context.Context, d contactDisclosureAudit) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, "disclosure:"+d.Outcome)
	if s.auditErrAt == d.Outcome {
		return errors.New("private disclosure audit failure")
	}
	s.disclosures = append(s.disclosures, d)
	return nil
}
func (s *contactStub) CustomerContact(_ context.Context, _, customerID, field string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.contactRead++
	s.log = append(s.log, "read:"+field)
	if s.readErr != nil {
		return "", false, s.readErr
	}
	if s.missing || customerID != revealCustomer {
		return "", false, nil
	}
	if field == "phone" {
		return revealPhone, true, nil
	}
	return revealEmail, true, nil
}

// revealConfig loads the operator scopes exactly as production does, from the
// environment, so the reveal grant is configuration-derived, never a claim.
func revealConfig(t *testing.T, reveal bool) adminConfig {
	t.Helper()
	base := testConfig()
	t.Setenv("LIVENTO_PLATFORM_ADMIN_SUBJECTS", operatorSubject)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_CONTACT_SUBJECTS", operatorSubject)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_PROFILES_JSON", "")
	grant := ""
	if reveal {
		grant = operatorSubject
	}
	t.Setenv("LIVENTO_PLATFORM_ADMIN_CONTACT_REVEAL_SUBJECTS", grant)
	c := loadConfig()
	c.Enabled, c.Secret, c.Scope, c.MerchantJWT, c.ReadDSN, c.AuditDSN = true, base.Secret, base.Scope, base.MerchantJWT, base.ReadDSN, base.AuditDSN
	return c
}

func revealPath(id string) string { return adminPrefix + "customers/" + id + "/contacts/reveal" }

func revealRequest(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func assertNoRawContact(t *testing.T, body string) {
	t.Helper()
	for _, raw := range []string{revealEmail, revealPhone, "alice.nguyen", "901234567"} {
		if strings.Contains(body, raw) {
			t.Fatalf("raw contact %q leaked: %s", raw, body)
		}
	}
}

// RED: the default directory must never deliver raw email/phone, must keep
// channel availability, and the masked form must be stable for UI use.
func TestContactDirectoryIsMaskedByDefault(t *testing.T) {
	c := revealConfig(t, true)
	repo := &maskedDirectoryRepo{stubRepository: &stubRepository{}}
	h := newHandler(c, repo, time.Now)
	var masks []map[string]any
	for i := 0; i < 2; i++ {
		w := request(h, "GET", adminPrefix+"users", adminToken(t, c))
		if w.Code != 200 {
			t.Fatalf("users: %d %s", w.Code, w.Body.String())
		}
		assertNoRawContact(t, w.Body.String())
		var out struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Items) != 2 {
			t.Fatalf("decode: %v %s", err, w.Body.String())
		}
		for _, item := range out.Items {
			if _, ok := item["email"]; ok {
				t.Fatalf("raw-capable email key present: %v", item)
			}
			if _, ok := item["phone"]; ok {
				t.Fatalf("raw-capable phone key present: %v", item)
			}
		}
		masks = append(masks, out.Items[0], out.Items[1])
	}
	first, noPhone := masks[0], masks[1]
	email, _ := first["email_masked"].(string)
	phone, _ := first["phone_masked"].(string)
	if email == "" || phone == "" || !strings.Contains(email, "@") || !strings.Contains(email, "*") || !strings.Contains(phone, "*") {
		t.Fatalf("masked channels must stay available and recognisable: %v", first)
	}
	if email == revealEmail || phone == revealPhone {
		t.Fatal("mask reproduced the raw value")
	}
	if masks[2]["email_masked"] != email || masks[2]["phone_masked"] != phone {
		t.Fatalf("mask must be deterministic: %v vs %v", masks[0], masks[2])
	}
	if noPhone["phone_masked"] != nil || noPhone["email_masked"] == nil {
		t.Fatalf("absent channel must be explicit null, present one masked: %v", noPhone)
	}
	if first["phone_verified_at"] != nil {
		t.Fatalf("phone verification must not be invented: %v", first["phone_verified_at"])
	}
}

// RED: reveal without the dedicated scope is a durable 403 before any raw read.
func TestContactRevealRequiresScopeBeforeRead(t *testing.T) {
	c := revealConfig(t, false)
	repo := newContactStub()
	h := newHandler(c, repo, time.Now)
	w := revealRequest(h, "POST", revealPath(revealCustomer), adminToken(t, c), `{"field":"email","purpose":"customer_support"}`)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_INSUFFICIENT_SCOPE") {
		t.Fatalf("reveal without admin.contacts.reveal: %d %s", w.Code, w.Body.String())
	}
	if repo.contactRead != 0 || len(repo.disclosures) != 0 {
		t.Fatalf("no raw read or disclosure without scope: reads=%d disclosures=%d", repo.contactRead, len(repo.disclosures))
	}
	if len(repo.audits) != 1 || repo.audits[0].Route != "contacts-reveal" || repo.audits[0].Outcome != "denied" || repo.audits[0].Subject != operatorSubject || repo.audits[0].Query != nil {
		t.Fatalf("scope denial must be audited on the reveal route: %+v", repo.audits)
	}
	repo.auditErr = errors.New("audit down")
	if w := revealRequest(h, "POST", revealPath(revealCustomer), adminToken(t, c), `{"field":"email","purpose":"customer_support"}`); w.Code != 503 {
		t.Fatalf("denial must fail closed without durable audit: %d", w.Code)
	}
	// The grant is advertised truthfully only to the configured subject.
	me := request(h, "GET", adminPrefix+"me", adminToken(t, c))
	if strings.Contains(me.Body.String(), "admin.contacts.reveal") {
		t.Fatalf("ungranted scope advertised: %s", me.Body.String())
	}
	granted := revealConfig(t, true)
	me = request(newHandler(granted, newContactStub(), time.Now), "GET", adminPrefix+"me", adminToken(t, granted))
	if !strings.Contains(me.Body.String(), `"admin.contacts.reveal"`) {
		t.Fatalf("granted reveal scope must be listed: %s", me.Body.String())
	}
}

// RED: field/purpose/case/body are allow-listed and rejected before any read.
func TestContactRevealRejectsInvalidRequestsBeforeRead(t *testing.T) {
	c := revealConfig(t, true)
	for name, tc := range map[string]struct{ path, body string }{
		"unknown-field":      {revealPath(revealCustomer), `{"field":"address","purpose":"customer_support"}`},
		"password-field":     {revealPath(revealCustomer), `{"field":"password_hash","purpose":"customer_support"}`},
		"all-fields":         {revealPath(revealCustomer), `{"field":"*","purpose":"customer_support"}`},
		"marketing-purpose":  {revealPath(revealCustomer), `{"field":"email","purpose":"marketing_outreach"}`},
		"free-text-purpose":  {revealPath(revealCustomer), `{"field":"email","purpose":"because I want to"}`},
		"missing-purpose":    {revealPath(revealCustomer), `{"field":"email"}`},
		"missing-field":      {revealPath(revealCustomer), `{"purpose":"customer_support"}`},
		"case-not-opaque":    {revealPath(revealCustomer), `{"field":"email","purpose":"customer_support","case_id":"alice@example.test"}`},
		"case-phone":         {revealPath(revealCustomer), `{"field":"email","purpose":"customer_support","case_id":"0901234567"}`},
		"unknown-key":        {revealPath(revealCustomer), `{"field":"email","purpose":"customer_support","value":"x"}`},
		"trailing-data":      {revealPath(revealCustomer), `{"field":"email","purpose":"customer_support"} {}`},
		"oversized":          {revealPath(revealCustomer), `{"field":"email","purpose":"customer_support","case_id":"` + strings.Repeat("a", 5000) + `"}`},
		"empty-body":         {revealPath(revealCustomer), ``},
		"non-uuid-customer":  {revealPath("alice@example.test"), `{"field":"email","purpose":"customer_support"}`},
		"nil-uuid-customer":  {revealPath("00000000-0000-0000-0000-000000000000"), `{"field":"email","purpose":"customer_support"}`},
		"upper-uuid":         {revealPath(strings.ToUpper(revealCustomer)), `{"field":"email","purpose":"customer_support"}`},
		"query-string-given": {revealPath(revealCustomer) + "?field=phone", `{"field":"email","purpose":"customer_support"}`},
	} {
		t.Run(name, func(t *testing.T) {
			repo := newContactStub()
			w := revealRequest(newHandler(c, repo, time.Now), "POST", tc.path, adminToken(t, c), tc.body)
			if w.Code != 400 || !strings.Contains(w.Body.String(), "PLATFORM_ADMIN_INVALID_REQUEST") {
				t.Fatalf("invalid reveal must be 400: %d %s", w.Code, w.Body.String())
			}
			if repo.contactRead != 0 || len(repo.disclosures) != 0 {
				t.Fatalf("invalid request read contact data: reads=%d disclosures=%d", repo.contactRead, len(repo.disclosures))
			}
			if len(repo.audits) != 1 || repo.audits[0].Route != "contacts-reveal" || repo.audits[0].Outcome != "invalid_request" {
				t.Fatalf("invalid reveal audit: %+v", repo.audits)
			}
			raw, _ := json.Marshal(repo.audits)
			if strings.Contains(string(raw), "alice") || strings.Contains(string(raw), "0901234567") {
				t.Fatalf("request content leaked into audit: %s", raw)
			}
		})
	}
	// Reads and other verbs on the reveal path are not a disclosure channel.
	for _, method := range []string{"GET", "PUT", "DELETE", "PATCH"} {
		repo := newContactStub()
		w := revealRequest(newHandler(c, repo, time.Now), method, revealPath(revealCustomer), adminToken(t, c), `{"field":"email","purpose":"customer_support"}`)
		if w.Code != 404 || repo.contactRead != 0 || len(repo.audits) != 1 || repo.audits[0].Route != "contacts-reveal" || repo.audits[0].Outcome != "invalid_request" {
			t.Fatalf("%s on reveal: %d reads=%d audits=%+v", method, w.Code, repo.contactRead, repo.audits)
		}
	}
}

// RED: an allowed reveal returns exactly the requested channel, after the
// authorization and outcome evidence are durable, with no raw value in audit.
func TestContactRevealReturnsOnlyRequestedFieldAfterAudit(t *testing.T) {
	c := revealConfig(t, true)
	for _, tc := range []struct{ field, purpose, caseID, want, other string }{
		{"email", "customer_support", revealCase, revealEmail, revealPhone},
		{"phone", "account_security", "", revealPhone, revealEmail},
		{"email", "billing_support", "", revealEmail, revealPhone},
		{"phone", "compliance", revealCase, revealPhone, revealEmail},
	} {
		t.Run(tc.field+"-"+tc.purpose, func(t *testing.T) {
			repo := newContactStub()
			token := adminToken(t, c)
			body := `{"field":"` + tc.field + `","purpose":"` + tc.purpose + `"`
			if tc.caseID != "" {
				body += `,"case_id":"` + tc.caseID + `"`
			}
			body += "}"
			w := revealRequest(newHandler(c, repo, time.Now), "POST", revealPath(revealCustomer), token, body)
			if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("allowed reveal: %d %s", w.Code, w.Body.String())
			}
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out["value"] != tc.want || out["field"] != tc.field || out["customer_id"] != revealCustomer || strings.Contains(w.Body.String(), tc.other) {
				t.Fatalf("must return exactly the requested channel: %s", w.Body.String())
			}
			if len(out) != 5 || out["disclosure_id"] == nil || out["disclosed_at"] == nil {
				t.Fatalf("reveal response must be minimal: %s", w.Body.String())
			}
			assertA4NoCredentials(t, out)
			if repo.contactRead != 1 {
				t.Fatalf("exactly one narrow read: %d", repo.contactRead)
			}
			wantLog := []string{"audit:contacts-reveal:allowed", "disclosure:authorized", "read:" + tc.field, "disclosure:disclosed"}
			if strings.Join(repo.log, ",") != strings.Join(wantLog, ",") {
				t.Fatalf("audit must precede read and return: %v", repo.log)
			}
			if len(repo.disclosures) != 2 {
				t.Fatalf("authorized + disclosed evidence: %+v", repo.disclosures)
			}
			for _, d := range repo.disclosures {
				if d.Subject != operatorSubject || d.SessionJTI != jtiOf(t, token) || d.CustomerID != revealCustomer || d.Field != tc.field || d.Purpose != tc.purpose || d.CaseID != tc.caseID || d.RequestID != out["disclosure_id"] {
					t.Fatalf("disclosure evidence: %+v", d)
				}
			}
			raw, _ := json.Marshal(append([]any{repo.disclosures}, repo.audits))
			assertNoRawContact(t, string(raw))
		})
	}
}

// RED: audit or store failures fail closed with no contact value.
func TestContactRevealFailsClosedWithoutDurableAudit(t *testing.T) {
	c := revealConfig(t, true)
	body := `{"field":"email","purpose":"customer_support"}`
	for name, tc := range map[string]struct {
		setup     func(*contactStub)
		code      int
		errCode   string
		readCount int
	}{
		"general-audit-down": {func(s *contactStub) { s.auditErr = errors.New("down") }, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE", 0},
		"authorize-down":     {func(s *contactStub) { s.auditErrAt = "authorized" }, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE", 0},
		"outcome-down":       {func(s *contactStub) { s.auditErrAt = "disclosed" }, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE", 1},
		"read-down":          {func(s *contactStub) { s.readErr = errors.New("private db failure") }, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE", 1},
		"not-found":          {func(s *contactStub) { s.missing = true }, 404, "PLATFORM_ADMIN_CONTACT_UNAVAILABLE", 1},
	} {
		t.Run(name, func(t *testing.T) {
			repo := newContactStub()
			tc.setup(repo)
			w := revealRequest(newHandler(c, repo, time.Now), "POST", revealPath(revealCustomer), adminToken(t, c), body)
			if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.errCode) || repo.contactRead != tc.readCount {
				t.Fatalf("got %d %s reads=%d log=%v", w.Code, w.Body.String(), repo.contactRead, repo.log)
			}
			assertNoRawContact(t, w.Body.String())
			if strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), `"value"`) {
				t.Fatalf("failure leaked internals or a value: %s", w.Body.String())
			}
		})
	}
	// Outcome evidence is recorded for unsuccessful reads.
	repo := newContactStub()
	repo.missing = true
	revealRequest(newHandler(c, repo, time.Now), "POST", revealPath(revealCustomer), adminToken(t, c), body)
	if len(repo.disclosures) != 2 || repo.disclosures[1].Outcome != "not_found" {
		t.Fatalf("not_found outcome evidence: %+v", repo.disclosures)
	}
	// A repository without a contact store can never disclose.
	none := newHandler(c, &stubRepository{}, time.Now)
	if w := revealRequest(none, "POST", revealPath(revealCustomer), adminToken(t, c), body); w.Code != 503 {
		t.Fatalf("missing contact store must fail closed: %d %s", w.Code, w.Body.String())
	}
}

// RED: every session/auth failure stays fail closed on the reveal route and
// leaves reveal-route evidence without reading contact data.
func TestContactRevealSessionFailuresFailClosed(t *testing.T) {
	c := revealConfig(t, true)
	body := `{"field":"email","purpose":"customer_support"}`
	sessions := newMemorySessions()
	mint := func(cfg adminConfig, register bool, at time.Time) string {
		token, s, err := issueSessionToken(cfg, operatorSubject, 5*time.Minute, at)
		if err != nil {
			t.Fatal(err)
		}
		if register {
			_ = sessions.RegisterSession(context.Background(), s, at)
		}
		return token
	}
	wrongIss, wrongAud := c, c
	wrongIss.Issuer, wrongAud.Audience = "other-issuer", "other-audience"
	revoked := mint(c, true, time.Now().UTC())
	_ = sessions.RevokeSession(context.Background(), jtiOf(t, revoked), operatorSubject, time.Now())
	now := time.Now()
	legacy, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: operatorSubject, Issuer: c.Issuer, Audience: jwt.ClaimStrings{c.Audience},
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute))}, UserID: operatorSubject, TokenType: "platform_admin", Role: "platform_admin"}).SignedString([]byte(c.Secret))
	for name, tc := range map[string]struct {
		token   string
		code    int
		outcome string
		down    bool
	}{
		"wrong-issuer":   {mint(wrongIss, false, time.Now().UTC()), 401, "denied", false},
		"wrong-audience": {mint(wrongAud, false, time.Now().UTC()), 401, "denied", false},
		"revoked":        {revoked, 401, "denied", false},
		"expired":        {mint(c, true, time.Now().UTC().Add(-time.Hour)), 401, "denied", false},
		"unregistered":   {mint(c, false, time.Now().UTC()), 401, "denied", false},
		"no-jti":         {legacy, 401, "denied", false},
		"merchant":       {merchantToken(t, c, "owner"), 403, "denied", false},
		"store-down":     {mint(c, true, time.Now().UTC()), 503, "unavailable", true},
	} {
		t.Run(name, func(t *testing.T) {
			repo := newContactStub()
			store := sessions
			if tc.down {
				store = newMemorySessions()
				store.err = errors.New("connection refused")
			}
			w := revealRequest(newHandler(c, repo, time.Now, withSessions(store)), "POST", revealPath(revealCustomer), tc.token, body)
			if w.Code != tc.code || repo.contactRead != 0 || len(repo.disclosures) != 0 || strings.Contains(w.Body.String(), `"value"`) {
				t.Fatalf("got %d %s reads=%d disclosures=%d", w.Code, w.Body.String(), repo.contactRead, len(repo.disclosures))
			}
			if len(repo.audits) != 1 || repo.audits[0].Route != "contacts-reveal" || repo.audits[0].Outcome != tc.outcome {
				t.Fatalf("reveal-route session evidence: %+v", repo.audits)
			}
		})
	}
}

// RED: migration 71 stores bounded, opaque disclosure evidence only, is
// append-only, and grants the audit role INSERT alone.
func TestContactDisclosureMigrationCannotStoreRawContact(t *testing.T) {
	up, err := os.ReadFile("../../migrations/000071_platform_admin_contact_disclosure_audit.up.sql")
	if err != nil {
		t.Fatalf("migration 000071 up must exist: %v", err)
	}
	down, err := os.ReadFile("../../migrations/000071_platform_admin_contact_disclosure_audit.down.sql")
	if err != nil {
		t.Fatalf("migration 000071 down must exist: %v", err)
	}
	sql := strings.ToLower(string(up))
	table := regexp.MustCompile(`(?s)create table if not exists public\.platform_admin_contact_disclosure_audit \((.*?)\n\);`).FindStringSubmatch(sql)
	if table == nil {
		t.Fatal("disclosure audit table definition missing")
	}
	allowed := map[string]string{
		"id": "uuid", "disclosure_id": "uuid", "operator_subject_id": "uuid", "session_jti": "uuid", "customer_id": "uuid",
		"contact_field": "varchar", "purpose": "varchar", "case_id": "uuid", "outcome": "varchar", "recorded_at": "timestamptz",
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(table[1], "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || fields[0] == "constraint" || fields[0] == "unique" || fields[0] == "check" || fields[0] == "primary" {
			continue
		}
		name, typ := fields[0], strings.TrimRight(fields[1], ",")
		want, ok := allowed[name]
		if !ok || !strings.HasPrefix(typ, want) {
			t.Fatalf("column %s %s could carry a raw contact value", name, typ)
		}
		seen[name] = true
	}
	if len(seen) != len(allowed) {
		t.Fatalf("columns: %v", seen)
	}
	for _, clause := range []string{
		"contact_field in ('email', 'phone')",
		"purpose in ('customer_support', 'account_security', 'billing_support', 'compliance')",
		"outcome in ('authorized', 'disclosed', 'not_found', 'unavailable')",
		"before update or delete on public.platform_admin_contact_disclosure_audit",
		"before truncate on public.platform_admin_contact_disclosure_audit",
		"revoke all on public.platform_admin_contact_disclosure_audit from public",
		"grant insert on public.platform_admin_contact_disclosure_audit to %i",
		"'contacts-reveal'",
	} {
		if !strings.Contains(sql, clause) {
			t.Fatalf("migration 71 missing %q", clause)
		}
	}
	for _, forbidden := range []string{"marketing", "grant select", "grant update", "grant delete", "value text", "email text", "phone text", "text not null"} {
		if strings.Contains(sql, forbidden) {
			t.Fatalf("migration 71 must not contain %q", forbidden)
		}
	}
	d := strings.ToLower(string(down))
	if !strings.Contains(d, "raise exception") || !strings.Contains(d, "drop table if exists public.platform_admin_contact_disclosure_audit") {
		t.Fatal("down migration must refuse to erase disclosure evidence and otherwise drop the table")
	}
}
