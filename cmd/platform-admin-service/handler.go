package main

import (
	"context"
	"errors"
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
)

const adminPrefix = "/api/v1/platform-admin/"

type query struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Limit  int       `json:"limit"`
	Offset int       `json:"offset"`
}
type window struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}
type auditRecord struct {
	Subject, Route, Outcome string
	Query                   *query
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
}

func newHandler(c adminConfig, r repository, now func() time.Time) *handler {
	return &handler{cfg: c, repo: r, now: now, rates: map[string]int{}}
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
	subject, status := h.authenticate(r)
	if status != 0 {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "denied"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, status, "PLATFORM_ADMIN_FORBIDDEN")
		return
	}
	now := h.now().UTC()
	if !h.allowed(subject, now) {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "rate_limited"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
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
	result, err := h.repo.Dashboard(ctx, q, h.cfg.Scope, now)
	if err != nil {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "unavailable", Query: &q})
		writeError(w, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	result.CostInputs = h.cfg.costInputs()
	writeJSON(w, 200, result)
}
