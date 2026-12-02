package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/livento/livento/pkg/middleware"
)

// adminSession is the durable server-side state behind one operator access
// token. Only the opaque jti, subject and lifetime are stored; never token bytes.
type adminSession struct {
	JTI, Subject        string
	IssuedAt, ExpiresAt time.Time
}

// sessionStore is shared by every service instance (PostgreSQL in production),
// so a logout on one instance is visible to the next request on any instance.
type sessionStore interface {
	RegisterSession(ctx context.Context, s adminSession, now time.Time) error
	ActiveSession(ctx context.Context, jti, subject string, now time.Time) (adminSession, bool, error)
	RevokeSession(ctx context.Context, jti, subject string, now time.Time) error
}

func withSessions(s sessionStore) handlerOption {
	return func(h *handler) { h.sessions = s }
}

func (h *handler) sessionStore() sessionStore {
	if h.sessions != nil {
		return h.sessions
	}
	if s, ok := h.repo.(sessionStore); ok {
		return s
	}
	return nil
}

func issueSessionToken(c adminConfig, subject string, ttl time.Duration, now time.Time) (string, adminSession, error) {
	if !safeSubject(subject) || !c.Subjects[subject] || len(c.Secret) < 32 || c.Secret == c.MerchantJWT.Secret || c.Issuer == "" || c.Audience == "" ||
		c.Issuer == c.MerchantJWT.Issuer || c.Audience == c.MerchantJWT.Audience || ttl <= 0 || ttl > 15*time.Minute {
		return "", adminSession{}, errors.New("opaque allowlisted subject, distinct operator key and TTL of 1s..15m required")
	}
	// NumericDate has second precision; the stored lifetime matches the token exactly.
	issued := now.UTC().Truncate(time.Second)
	s := adminSession{JTI: uuid.NewString(), Subject: subject, IssuedAt: issued, ExpiresAt: issued.Add(ttl)}
	claims := middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{ID: s.JTI, Subject: subject, Issuer: c.Issuer, Audience: jwt.ClaimStrings{c.Audience},
		IssuedAt: jwt.NewNumericDate(s.IssuedAt), NotBefore: jwt.NewNumericDate(s.IssuedAt), ExpiresAt: jwt.NewNumericDate(s.ExpiresAt)}, UserID: subject, TokenType: "platform_admin", Role: "platform_admin"}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(c.Secret))
	if err != nil {
		return "", adminSession{}, err
	}
	return token, s, nil
}

// startSession registers the session before the token is released: a token
// whose jti is not durable would be rejected by every instance anyway.
func startSession(ctx context.Context, store sessionStore, c adminConfig, subject string, ttl time.Duration, now time.Time) (string, adminSession, error) {
	if store == nil {
		return "", adminSession{}, errors.New("session store unavailable")
	}
	token, s, err := issueSessionToken(c, subject, ttl, now)
	if err != nil {
		return "", adminSession{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := store.RegisterSession(ctx, s, now); err != nil {
		return "", adminSession{}, errSessionUnavailable
	}
	return token, s, nil
}

var errSessionUnavailable = errors.New("session store unavailable")

func validJTI(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id.String() == s && id != uuid.Nil
}

// activeSession: 0 = active; 401 = unknown, revoked, expired or legacy (no jti),
// all indistinguishable; 503 = the shared store could not prove the session.
func (h *handler) activeSession(ctx context.Context, subject, jti string, now time.Time) (adminSession, int) {
	store := h.sessionStore()
	if store == nil {
		return adminSession{}, http.StatusServiceUnavailable
	}
	if !validJTI(jti) {
		return adminSession{}, http.StatusUnauthorized
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	s, ok, err := store.ActiveSession(ctx, jti, subject, now)
	if err != nil {
		return adminSession{}, http.StatusServiceUnavailable
	}
	if !ok {
		return adminSession{}, http.StatusUnauthorized
	}
	return s, 0
}

// verifyForLogout authenticates a token exactly like a read (signature,
// issuer, audience, operator claims, allowlisted subject) except that an
// expired token is accepted: ending an already-dead session is harmless and
// keeps logout idempotent. It never re-enables anything.
func (h *handler) verifyForLogout(r *http.Request, now time.Time) (subject, jti string, status int) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") || len(header) > 8192 {
		return "", "", http.StatusUnauthorized
	}
	raw := strings.TrimPrefix(header, "Bearer ")
	claims := &middleware.Claims{}
	t, err := jwt.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) { return []byte(h.cfg.Secret), nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithoutClaimsValidation())
	if h.cfg.Secret == "" || err != nil || !t.Valid || claims.Issuer != h.cfg.Issuer || len(claims.Audience) != 1 || claims.Audience[0] != h.cfg.Audience {
		if merchant, e := parseToken(raw, h.cfg.MerchantJWT); e == nil && merchant.TokenType == "access" {
			if safeSubject(merchant.UserID) {
				subject = merchant.UserID
			}
			return subject, "", http.StatusForbidden
		}
		return "", "", http.StatusUnauthorized
	}
	if safeSubject(claims.Subject) {
		subject = claims.Subject
	}
	if !validOperatorClaims(h.cfg, subject, claims) || claims.IssuedAt.Time.After(now.Add(time.Minute)) || claims.NotBefore.Time.After(now) {
		return subject, "", http.StatusForbidden
	}
	return subject, claims.ID, 0
}

func validOperatorClaims(c adminConfig, subject string, claims *middleware.Claims) bool {
	return subject != "" && c.Subjects[subject] && claims.UserID == subject && claims.Role == "platform_admin" && claims.TokenType == "platform_admin" &&
		claims.IssuedAt != nil && claims.NotBefore != nil && claims.ExpiresAt != nil && claims.ExpiresAt.Time.Sub(claims.IssuedAt.Time) <= 15*time.Minute &&
		!claims.ExpiresAt.Time.Before(claims.IssuedAt.Time) && claims.TenantID == "" && claims.WorkspaceID == "" && len(claims.TenantIDs) == 0 &&
		len(claims.WorkspaceIDs) == 0 && len(claims.TenantRoles) == 0 && len(claims.Permissions) == 0
}

// logout is the one narrow state-changing exception to the read-only Admin
// API. Every authentic token gets the same 204 whether its session is active,
// already revoked, expired or unknown, so the response never reveals session
// state. Revocation is written before the audit so an audit outage can never
// leave a session the operator asked to end still active; a retry is idempotent.
func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	now := h.now().UTC()
	subject, jti, status := h.verifyForLogout(r, now)
	if status != 0 {
		if err := h.auditBounded(r.Context(), r, auditRecord{Subject: subject, Route: "logout", Outcome: "denied"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, status, "PLATFORM_ADMIN_FORBIDDEN")
		return
	}
	if !h.allowed(subject, now) {
		if err := h.auditBounded(r.Context(), r, auditRecord{Subject: subject, Route: "logout", Outcome: "rate_limited"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
		return
	}
	store := h.sessionStore()
	if store == nil {
		writeError(w, 503, "PLATFORM_ADMIN_SESSION_UNAVAILABLE")
		return
	}
	if validJTI(jti) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		err := store.RevokeSession(ctx, jti, subject, now)
		cancel()
		if err != nil {
			_ = h.auditBounded(r.Context(), r, auditRecord{Subject: subject, Route: "logout", Outcome: "unavailable"})
			writeError(w, 503, "PLATFORM_ADMIN_SESSION_UNAVAILABLE")
			return
		}
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "logout", Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNoContent)
}

// Route scopes. No business sub-roles are defined by the product spec, so the
// model is the smallest deny-by-default split: every operator may read
// aggregates/analytics; contact-bearing routes (customer contact fields,
// raw feedback text, survey contact details) additionally need contacts:read,
// granted only to subjects explicitly listed in
// LIVENTO_PLATFORM_ADMIN_CONTACT_SUBJECTS. Scopes are derived server-side
// from configuration, never trusted from token claims.
const (
	scopeAnalyticsRead = "analytics:read"
	scopeContactsRead  = "contacts:read"
)

var contactRoutes = map[string]bool{"users": true, "feedback-list": true, "survey-contacts": true, "customer-detail": true}

// admin.contacts.reveal (raw single-channel disclosure) is a separate grant from
// LIVENTO_PLATFORM_ADMIN_CONTACT_REVEAL_SUBJECTS; contacts:read alone sees masks.
func (c adminConfig) scopesFor(subject string) []string {
	scopes := []string{scopeAnalyticsRead}
	if c.FinanceReadSubjects[subject] {
		scopes = append(scopes, financeScope)
	}
	if c.ContactSubjects[subject] {
		scopes = append(scopes, scopeContactsRead)
	}
	if c.ContactRevealSubjects[subject] {
		scopes = append(scopes, scopeContactsReveal)
	}
	if c.ProfileManageSubjects[subject] {
		scopes = append(scopes, "admin.customers.manage_profile")
	}
	if c.UserManageSubjects[subject] {
		scopes = append(scopes, "admin.users.manage")
	}
	if c.SupportReadSubjects[subject] {
		scopes = append(scopes, "admin.support.read")
	}
	if c.SupportManageSubjects[subject] {
		scopes = append(scopes, "admin.support.manage")
	}
	if c.MediaOrderSubjects[subject] {
		scopes = append(scopes, "admin.media_orders.manage")
	}
	return scopes
}
func (c adminConfig) routeAllowed(subject, route string) bool {
	if strings.HasPrefix(route, "finance-") {
		return c.FinanceReadSubjects[subject]
	}
	if route == "support-command" {
		return c.SupportManageSubjects[subject]
	}
	if strings.HasPrefix(route, "support-") {
		return c.SupportReadSubjects[subject]
	}
	if route == "customer-profile" {
		return c.ProfileManageSubjects[subject]
	}
	if route == "customer-state" {
		return c.UserManageSubjects[subject]
	}
	if route == routeContactsReveal {
		return c.ContactRevealSubjects[subject]
	}
	return !contactRoutes[route] || c.ContactSubjects[subject]
}

type adminProfile struct {
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url,omitempty"`
}

// parseProfiles reads operator-supplied display identity. Nothing is guessed:
// a subject without a configured profile gets the explicit role fallback.
func parseProfiles(raw string, subjects map[string]bool) (map[string]adminProfile, error) {
	out := map[string]adminProfile{}
	if strings.TrimSpace(raw) == "" {
		return out, nil
	}
	if len(raw) > 64<<10 {
		return nil, errors.New("operator profiles too large")
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var in map[string]adminProfile
	if err := dec.Decode(&in); err != nil || dec.More() {
		return nil, errors.New("operator profiles must be a JSON object of subject to {display_name, avatar_url}")
	}
	for subject, p := range in {
		if !safeSubject(subject) || !subjects[subject] {
			return nil, errors.New("operator profile for a subject that is not an allowlisted operator")
		}
		p.DisplayName = strings.TrimSpace(p.DisplayName)
		if p.DisplayName == "" || len([]rune(p.DisplayName)) > 80 || strings.IndexFunc(p.DisplayName, unicode.IsControl) >= 0 {
			return nil, errors.New("operator display name must be 1..80 printable characters")
		}
		if p.AvatarURL != "" {
			u, err := url.Parse(p.AvatarURL)
			if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(p.AvatarURL) > 512 || u.Fragment != "" {
				return nil, errors.New("operator avatar must be an https URL without credentials")
			}
		}
		out[subject] = p
	}
	return out, nil
}

type meSession struct {
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
}
type meResponse struct {
	Subject           string    `json:"subject"`
	DisplayName       string    `json:"display_name"`
	DisplayNameSource string    `json:"display_name_source"`
	AvatarURL         *string   `json:"avatar_url"`
	Role              string    `json:"role"`
	Scopes            []string  `json:"scopes"`
	Session           meSession `json:"session"`
}

const roleFallbackDisplayName = "Platform administrator"

func (h *handler) serveMe(w http.ResponseWriter, r *http.Request, subject string, s adminSession) {
	if r.URL.RawQuery != "" {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "me", Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 400, "PLATFORM_ADMIN_INVALID_QUERY")
		return
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "me", Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	out := meResponse{Subject: subject, DisplayName: roleFallbackDisplayName, DisplayNameSource: "role_fallback", Role: "platform_admin",
		Scopes: h.cfg.scopesFor(subject), Session: meSession{IssuedAt: s.IssuedAt.UTC(), ExpiresAt: s.ExpiresAt.UTC()}}
	if p, ok := h.cfg.Profiles[subject]; ok {
		out.DisplayName, out.DisplayNameSource = p.DisplayName, "configured"
		if p.AvatarURL != "" {
			avatar := p.AvatarURL
			out.AvatarURL = &avatar
		}
	}
	writeJSON(w, 200, out)
}
