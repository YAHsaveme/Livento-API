package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"golang.org/x/crypto/bcrypt"
)

const adminPrefix = "/api/v1/platform-admin/"

type query struct {
	From                time.Time `json:"from"`
	To                  time.Time `json:"to"`
	Limit               int       `json:"limit"`
	Offset              int       `json:"offset"`
	LowBalanceThreshold *float64  `json:"-"`
}
type window struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}
type auditRecord struct {
	Subject, Route, Outcome string
	Query                   *query
	Count                   int // events summarized by a denied_summary row; 0 means a single event
}
type repository interface {
	Dashboard(context.Context, query, string, time.Time) (dashboard, error)
	Audit(context.Context, auditRecord) error
}
type handler struct {
	cfg       adminConfig
	repo      repository
	now       func() time.Time
	mu        sync.Mutex
	rateStart time.Time
	rates     map[string]int
	// Credit grants (M4): a tighter per-subject budget for writes, and the usage-service client.
	writeStart time.Time
	writes     map[string]int
	granter    creditGranter
	adm        admission
	denySem    chan struct{} // reserves audit connections for authenticated reads
	loginMu    sync.Mutex
	loginMin   time.Time
	loginFail  int // failed + in-flight attempts in the current minute
	dummy      []byte
}

// Bounded evidence for denied/unauthenticated/rate-limited traffic. These rows are
// written only within a global and a per-source per-second budget; everything above
// is counted and later summarized in one denied_summary row per window.
const (
	denyGlobalPerSecond = 50
	denyPerSource       = 20
	denySummaryWindow   = time.Minute
	denyConcurrentDB    = 2
)

type admission struct {
	mu         sync.Mutex
	second     time.Time
	global     int
	perSource  map[string]int // only admitted sources: at most denyGlobalPerSecond entries
	suppressed int
	sumStart   time.Time
}

// admit reports whether this denied event may be written now, and how many
// previously suppressed events should be flushed as a summary row.
func (a *admission) admit(source string, now time.Time) (ok bool, flush int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if sec := now.Truncate(time.Second); !sec.Equal(a.second) {
		a.second, a.global, a.perSource = sec, 0, map[string]int{}
	}
	if a.sumStart.IsZero() {
		a.sumStart = now
	}
	if a.suppressed > 0 && now.Sub(a.sumStart) >= denySummaryWindow {
		flush, a.suppressed, a.sumStart = a.suppressed, 0, now
	}
	if a.global >= denyGlobalPerSecond || a.perSource[source] >= denyPerSource {
		a.suppressed++
		return false, flush
	}
	a.global++
	a.perSource[source]++
	return true, flush
}
func (a *admission) addSuppressed(n int) {
	a.mu.Lock()
	a.suppressed += n
	a.mu.Unlock()
}

// auditBounded never lets unauthenticated, denied or rate-limited traffic exhaust the
// audit pool or table: over-budget events are counted, not written.
func (h *handler) auditBounded(ctx context.Context, r *http.Request, a auditRecord) error {
	source, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		source = r.RemoteAddr
	}
	ok, flush := h.adm.admit(source, h.now())
	if !ok && flush == 0 {
		return nil
	}
	select {
	case h.denySem <- struct{}{}:
		defer func() { <-h.denySem }()
	default:
		h.adm.addSuppressed(flush + b2i(ok))
		return nil
	}
	if flush > 0 {
		if err := h.audit(ctx, auditRecord{Route: "unknown", Outcome: "denied_summary", Count: flush}); err != nil {
			h.adm.addSuppressed(flush)
		}
	}
	if !ok {
		return nil
	}
	return h.audit(ctx, a)
}
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func newHandler(c adminConfig, r repository, now func() time.Time) *handler {
	h := &handler{cfg: c, repo: r, now: now, rates: map[string]int{}, writes: map[string]int{}, denySem: make(chan struct{}, denyConcurrentDB)}
	if c.LoginEmail != "" {
		h.dummy = newDummyHash(c.LoginHash)
	}
	return h
}
func safeSubject(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id.String() == s && id != uuid.Nil
}

func parseToken(raw string, cfg config.JWTConfig) (*middleware.Claims, error) {
	if cfg.Secret == "" || cfg.Issuer == "" || cfg.Audience == "" {
		return nil, errors.New("unconfigured verifier")
	}
	t, err := jwt.ParseWithClaims(raw, &middleware.Claims{}, func(t *jwt.Token) (any, error) { return []byte(cfg.Secret), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(cfg.Issuer), jwt.WithAudience(cfg.Audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || !t.Valid {
		return nil, errors.New("invalid token")
	}
	claims, ok := t.Claims.(*middleware.Claims)
	if !ok {
		return nil, errors.New("invalid claims")
	}
	return claims, nil
}
func (h *handler) authenticate(r *http.Request) (subject string, status int) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") || len(header) > 8192 {
		return "", http.StatusUnauthorized
	}
	raw := strings.TrimPrefix(header, "Bearer ")
	claims, err := parseToken(raw, config.JWTConfig{Secret: h.cfg.Secret, Issuer: h.cfg.Issuer, Audience: h.cfg.Audience})
	if err != nil {
		// A cryptographically verified merchant token is denied for every role.
		// Unknown/malformed token bytes never become an audit subject.
		merchant, e := parseToken(raw, h.cfg.MerchantJWT)
		if e == nil && merchant.TokenType == "access" {
			if safeSubject(merchant.UserID) {
				subject = merchant.UserID
			}
			return subject, http.StatusForbidden
		}
		return "", http.StatusUnauthorized
	}
	if safeSubject(claims.Subject) {
		subject = claims.Subject
	}
	if subject == "" || !h.cfg.Subjects[subject] || claims.UserID != subject || claims.Role != "platform_admin" || claims.TokenType != "platform_admin" ||
		claims.IssuedAt == nil || claims.NotBefore == nil || claims.ExpiresAt == nil || claims.ExpiresAt.Time.Sub(claims.IssuedAt.Time) > 15*time.Minute ||
		claims.ExpiresAt.Time.Before(claims.IssuedAt.Time) || claims.TenantID != "" || claims.WorkspaceID != "" || len(claims.TenantIDs) > 0 || len(claims.WorkspaceIDs) > 0 || len(claims.TenantRoles) > 0 || len(claims.Permissions) > 0 {
		return subject, http.StatusForbidden
	}
	return subject, 0
}
func parseQuery(values url.Values, now time.Time) (query, error) {
	q := query{To: now.UTC(), Limit: 25}
	for k, v := range values {
		if (k != "from" && k != "to" && k != "limit" && k != "offset") || len(v) != 1 || v[0] == "" {
			return q, errors.New("invalid query")
		}
	}
	var err error
	if s := values.Get("to"); s != "" {
		q.To, err = time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return q, err
		}
	}
	q.From = q.To.Add(-24 * time.Hour)
	if s := values.Get("from"); s != "" {
		q.From, err = time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return q, err
		}
	}
	if s := values.Get("limit"); s != "" {
		q.Limit, err = strconv.Atoi(s)
		if err != nil {
			return q, err
		}
	}
	if s := values.Get("offset"); s != "" {
		q.Offset, err = strconv.Atoi(s)
		if err != nil {
			return q, err
		}
	}
	q.From, q.To = q.From.UTC(), q.To.UTC()
	if !q.To.After(q.From) || q.To.Sub(q.From) > 31*24*time.Hour || q.To.After(now.UTC().Add(time.Minute)) || q.Limit < 1 || q.Limit > 100 || q.Offset < 0 || q.Offset > 10000 {
		return q, errors.New("query exceeds bounds")
	}
	return q, nil
}
func (h *handler) audit(ctx context.Context, a auditRecord) error {
	if h.repo == nil {
		return errors.New("audit unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return h.repo.Audit(ctx, a)
}
func (h *handler) allowed(subject string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rateStart.IsZero() || now.Sub(h.rateStart) >= time.Minute {
		h.rateStart = now
		clear(h.rates)
	}
	// Only allowlisted administrators reach this map, so its size is <=100.
	h.rates[subject]++
	return h.rates[subject] <= 30
}
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		writeJSON(w, 200, map[string]string{"status": "ok", "service": "platform-admin-service"})
		return
	}
	if !h.cfg.Enabled || !strings.HasPrefix(r.URL.Path, adminPrefix) {
		http.NotFound(w, r)
		return
	}
	route := "unknown"
	if r.URL.Path == adminPrefix+"dashboard" {
		route = "dashboard"
	}
	if r.URL.Path == adminPrefix+"authoring-settings" {
		route = "authoring-settings"
	}
	if cr := creditRouteOf(r.URL.Path); cr != "" {
		route = cr
	}
	if r.URL.Path == adminPrefix+"login" {
		h.login(w, r)
		return
	}
	subject, status := h.authenticate(r)
	if status != 0 {
		if err := h.auditBounded(r.Context(), r, auditRecord{Subject: subject, Route: route, Outcome: "denied"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, status, "PLATFORM_ADMIN_FORBIDDEN")
		return
	}
	now := h.now().UTC()
	if !h.allowed(subject, now) {
		if err := h.auditBounded(r.Context(), r, auditRecord{Subject: subject, Route: route, Outcome: "rate_limited"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
		return
	}
	if route == "authoring-settings" {
		h.authoringSettings(w, r, subject)
		return
	}
	if route == creditCommandsRoute || route == creditSummaryRoute {
		h.creditAPI(w, r, subject, route)
		return
	}
	if route == "unknown" || r.Method != http.MethodGet {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	values, parseErr := url.ParseQuery(r.URL.RawQuery)
	q, err := parseQuery(values, now)
	if parseErr != nil || err != nil {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 400, "PLATFORM_ADMIN_INVALID_QUERY")
		return
	}
	// Fail closed: no read is executed until its normalized scope is durable.
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "allowed", Query: &q}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	q.LowBalanceThreshold, _, _ = parseCost(h.cfg.LowBalanceThreshold)
	result, err := h.repo.Dashboard(ctx, q, h.cfg.Scope, now)
	if err != nil {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "unavailable", Query: &q})
		writeError(w, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	result.CostInputs = h.cfg.costInputs()
	result.Metrics = append(result.Metrics, configuredBusiness(h.cfg, result.Metrics)...)
	writeJSON(w, 200, result)
}

// dummyHash keeps the unknown-email path as slow as the known-email path.
// It is generated at the configured cost so both paths do the same work.
func newDummyHash(realHash string) []byte {
	cost, err := bcrypt.Cost([]byte(realHash))
	if err != nil {
		cost = bcrypt.DefaultCost
	}
	h, _ := bcrypt.GenerateFromPassword([]byte("livento-dummy-password"), cost)
	return h
}

const loginFailuresPerMinute = 10

// loginAllowed atomically reserves one attempt slot (counting in-flight attempts) and caps attempts globally per minute (one operator account, so a
// global cap is enough; ponytail: add per-source limits if more operators are added).
func (h *handler) loginAllowed(now time.Time) bool {
	h.loginMu.Lock()
	defer h.loginMu.Unlock()
	if h.loginMin.IsZero() || now.Sub(h.loginMin) >= time.Minute {
		h.loginMin, h.loginFail = now, 0
	}
	if h.loginFail >= loginFailuresPerMinute {
		return false
	}
	h.loginFail++
	return true
}

// loginSucceeded gives the reserved slot back: only failures stay counted.
func (h *handler) loginSucceeded() {
	h.loginMu.Lock()
	h.loginFail--
	h.loginMu.Unlock()
}

// login exchanges the configured operator email and password for the same 15-minute
// operator token that -issue-token prints. Audit route is "unknown" so no migration is
// needed; the outcome (allowed/denied/rate_limited) carries the result.
func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	if h.cfg.LoginEmail == "" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	now := h.now().UTC()
	if !h.loginAllowed(now) {
		if err := h.auditBounded(r.Context(), r, auditRecord{Route: "unknown", Outcome: "rate_limited"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
		return
	}
	var body struct{ Email, Password string }
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	err := dec.Decode(&body)
	if err == nil && dec.Decode(&struct{}{}) != io.EOF {
		err = errors.New("trailing data")
	}
	if err != nil || len(body.Password) > 72 {
		if aerr := h.auditBounded(r.Context(), r, auditRecord{Route: "unknown", Outcome: "invalid_request"}); aerr != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 400, "PLATFORM_ADMIN_INVALID_QUERY")
		return
	}
	hash := []byte(h.cfg.LoginHash)
	emailOK := subtle.ConstantTimeCompare([]byte(strings.ToLower(strings.TrimSpace(body.Email))), []byte(h.cfg.LoginEmail)) == 1
	if !emailOK {
		hash = h.dummy
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(body.Password)) != nil || !emailOK {
		if err := h.auditBounded(r.Context(), r, auditRecord{Route: "unknown", Outcome: "denied"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 401, "PLATFORM_ADMIN_LOGIN_FAILED")
		return
	}
	if err := h.audit(r.Context(), auditRecord{Subject: h.cfg.LoginSubject, Route: "unknown", Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	token, err := issueToken(h.cfg, h.cfg.LoginSubject, 15*time.Minute, now)
	if err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	h.loginSucceeded()
	writeJSON(w, 200, map[string]any{"access_token": token, "expires_at": now.Add(15 * time.Minute)})
}
