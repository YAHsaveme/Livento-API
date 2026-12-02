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

// adminRateLimitPerMinute caps requests per operator per minute. The Tổng quan page fires 7-8 routes at once, so 30 was
// exhausted by a few page loads; 120 still stops a runaway client.
const adminRateLimitPerMinute = 120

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
	AdminOverview(context.Context, businessQuery) (AdminOverviewResult, error)
	AdminUsers(context.Context, businessQuery) (AdminUsersResult, error)
	AdminRevenue(context.Context, businessQuery) (AdminRevenueResult, error)
	AdminMerchants(context.Context, businessQuery) (AdminMerchantsResult, error)
	AdminAuditSecurity(context.Context, businessQuery) (AdminAuditSecurityResult, error)
}
type handler struct {
	cfg       adminConfig
	repo      repository
	analytics analyticsReader
	now       func() time.Time
	mu        sync.Mutex
	rateStart time.Time
	rates     map[string]int
	// Credit grants (M4): a tighter per-subject budget for writes, and the usage-service client.
	writeStart time.Time
	writes     map[string]int
	granter    creditGranter
	// Avatar administration: its own write budget, never shared with credit grants.
	// This also closes the idempotency-miss-to-apply window so concurrent copies of one request
	// cannot exhaust the local budget before the stored answer is available for replay.
	avatarWriteMu    sync.Mutex
	avatarWriteStart time.Time
	avatarWrites     map[string]int
	adm              admission
	denySem          chan struct{} // reserves audit connections for authenticated reads
	loginMu          sync.Mutex
	loginMin         time.Time
	loginFail        int // failed + in-flight attempts in the current minute
	dummy            []byte
	dummyMu          sync.Mutex
	dummies          map[int][]byte // dummy hashes per bcrypt cost, so an unknown email costs what the active hash costs
	sessions         sessionStore
	fx               *fxSource
	fxTimeout        time.Duration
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

func newHandler(c adminConfig, r repository, now func() time.Time, options ...handlerOption) *handler {
	h := &handler{cfg: c, repo: r, now: now, rates: map[string]int{}, writes: map[string]int{}, avatarWrites: map[string]int{}, denySem: make(chan struct{}, denyConcurrentDB)}
	for _, option := range options {
		if option != nil {
			option(h)
		}
	}
	if c.LoginEmail != "" {
		h.dummy = newDummyHash(c.LoginHash)
	}
	h.fx = newFXSource(c.FXProviderURL, c.Production, h.fxTimeout)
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
func (h *handler) authenticate(r *http.Request) (subject, jti string, status int) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") || len(header) > 8192 {
		return "", "", http.StatusUnauthorized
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
			return subject, "", http.StatusForbidden
		}
		return "", "", http.StatusUnauthorized
	}
	if safeSubject(claims.Subject) {
		subject = claims.Subject
	}
	if !validOperatorClaims(h.cfg, subject, claims) {
		return subject, "", http.StatusForbidden
	}
	return subject, claims.ID, 0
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
	q.From, q.To = q.From.UTC().Truncate(time.Microsecond), q.To.UTC().Truncate(time.Microsecond)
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
	return h.rates[subject] <= adminRateLimitPerMinute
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
	switch r.URL.Path {
	case adminPrefix + "dashboard", adminPrefix + "overview", adminPrefix + "users", adminPrefix + "revenue", adminPrefix + "merchants", adminPrefix + "audit-security":
		route = strings.TrimPrefix(r.URL.Path, adminPrefix)
	case adminPrefix + "analytics/web":
		route = "analytics-web"
	case adminPrefix + "operations/communications":
		route = "operations-communications"
	case adminPrefix + "revenue/orders":
		route = "revenue-orders"
	case adminPrefix + "costs/sessions":
		route = "costs-sessions"
	case adminPrefix + "analytics/studio":
		route = "analytics-studio"
	case adminPrefix + "analytics/realtime":
		route = "analytics-realtime"
	case adminPrefix + "analytics/geography":
		route = "analytics-geography"
	case adminPrefix + "data-quality":
		route = "data-quality"
	case adminPrefix + "feedback/summary":
		route = "feedback-summary"
	case adminPrefix + "feedback":
		route = "feedback-list"
	case adminPrefix + "survey-contacts":
		route = "survey-contacts"
	case adminPrefix + "me", adminPrefix + "logout", adminPrefix + "fx":
		route = strings.TrimPrefix(r.URL.Path, adminPrefix)
	default:
		if _, kind, ok := supportTarget(r.URL.Path); ok {
			route = kind
		}
		if _, kind, ok := customerTarget(r.URL.Path); ok {
			route = kind
		}
		if _, ok := contactRevealTarget(r.URL.Path); ok {
			route = routeContactsReveal
		}
	}
	if r.URL.Path == adminPrefix+"authoring-settings" {
		route = "authoring-settings"
	}
	// The audit table only knows the settings family; the flags view is audited under it (see system_flags.go), so the denied /
	// rate-limited / unavailable audit rows below must use the same name or the insert fails and the route answers 503 instead of 401.
	systemFlagsView := r.URL.Path == adminPrefix+"system-flags"
	if systemFlagsView {
		route = "authoring-settings"
	}
	if cr := creditRouteOf(r.URL.Path); cr != "" {
		route = cr
	}
	if pr := plansRouteOf(r.URL.Path, r.Method); pr != "" {
		route = pr
	}
	if rr := reportsRouteOf(r.URL.Path, r.Method); rr != "" {
		route = rr
	}
	if ar := avatarRouteOf(r.URL.Path, r.Method); ar != "" {
		route = ar
	}
	if lr := liveSessionsRouteOf(r.URL.Path, r.Method); lr != "" {
		route = lr
	}
	if tr := ttsEndpointRouteOf(r.URL.Path, r.Method); tr != "" {
		route = tr
	}
	if mr := mediaOrdersRouteOf(r.URL.Path, r.Method); mr != "" {
		route = mr
	}
	financeReport, financeFormat, financeLabel := financeRouteOf(r.URL.Path)
	if financeLabel != "" {
		route = financeLabel
	}
	if r.URL.Path == passwordPath {
		route = passwordRoute
	}
	if r.URL.Path == adminPrefix+"login" {
		h.login(w, r)
		return
	}
	if route == "logout" && r.Method == http.MethodPost {
		h.logout(w, r)
		return
	}
	subject, jti, status := h.authenticate(r)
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
	// Every request needs an active server-side session: logout on any instance
	// is enforced from the next request. Checked after the per-subject rate
	// limit so session lookups stay bounded.
	session, status := h.activeSession(r.Context(), subject, jti, now)
	if status == http.StatusServiceUnavailable {
		_ = h.auditBounded(r.Context(), r, auditRecord{Subject: subject, Route: route, Outcome: "unavailable"})
		writeError(w, 503, "PLATFORM_ADMIN_SESSION_UNAVAILABLE")
		return
	}
	if status != 0 {
		if err := h.auditBounded(r.Context(), r, auditRecord{Subject: subject, Route: route, Outcome: "denied"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, status, "PLATFORM_ADMIN_FORBIDDEN")
		return
	}
	if systemFlagsView {
		h.systemFlagsAPI(w, r, subject)
		return
	}
	if route == "authoring-settings" {
		h.authoringSettings(w, r, subject)
		return
	}
	if reportsRouteOf(r.URL.Path, r.Method) == route && route != "unknown" {
		h.reportsAPI(w, r, subject, route, now)
		return
	}
	if route == plansRoute || route == planCommandsRoute {
		h.plansAPI(w, r, subject, route)
		return
	}
	if route == creditCommandsRoute || route == creditSummaryRoute || route == tenantWalletsRoute {
		h.creditAPI(w, r, subject, route)
		return
	}
	if route == avatarsRoute || route == avatarCommandsRoute {
		h.avatarAPI(w, r, subject, route)
		return
	}
	if route == passwordRoute {
		h.changePassword(w, r, subject)
		return
	}
	if route == liveSessionsRoute || route == sessionCmdRoute {
		h.liveSessionsAPI(w, r, subject, route)
		return
	}
	if route == ttsEndpointRoute || route == ttsCommandRoute {
		h.ttsEndpointAPI(w, r, subject, route)
		return
	}
	if route == mediaOrdersReadRoute || route == mediaOrdersCmdRoute {
		h.mediaOrdersAPI(w, r, subject, route)
		return
	}
	// Reads are GET; contact reveal and owning-service commands use POST.
	method := http.MethodGet
	if route == routeContactsReveal || route == "customer-profile" || route == "customer-state" || route == "support-command" {
		method = http.MethodPost
	}
	if route == "unknown" || route == "logout" || r.Method != method {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	if financeLabel != "" {
		h.serveFinance(w, r, subject, financeReport, financeFormat, financeLabel, now)
		return
	}
	if !h.cfg.routeAllowed(subject, route) {
		// Deny-by-default contact scope: the denial is durable before the response.
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "denied"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 403, "PLATFORM_ADMIN_INSUFFICIENT_SCOPE")
		return
	}
	switch route {
	case "support-list", "support-detail", "support-history", "support-summary", "support-command":
		h.serveSupport(w, r, subject, route)
		return
	case "customer-detail":
		h.serveCustomerDetail(w, r, subject, now)
		return
	case "customer-profile", "customer-state":
		h.serveCustomerCommand(w, r, subject, route)
		return
	case "me":
		h.serveMe(w, r, subject, session)
		return
	case routeContactsReveal:
		h.serveContactReveal(w, r, subject, session, now)
		return
	case "fx":
		h.serveFX(w, r, subject, now)
		return
	}
	if isAnalyticsRoute(route) {
		h.serveAnalytics(w, r, subject, route, now)
		return
	}
	if isFeedbackRoute(route) {
		h.serveFeedback(w, r, subject, route, now)
		return
	}
	if isSurveyRoute(route) {
		h.serveSurvey(w, r, subject, now)
		return
	}
	values, parseErr := url.ParseQuery(r.URL.RawQuery)
	var q query
	var bq businessQuery
	var err error
	if route == "dashboard" {
		q, err = parseQuery(values, now)
	} else {
		if route == "operations-communications" {
			for key := range values {
				if key != "from" && key != "to" && key != "bucket" && key != "limit" && key != "offset" {
					parseErr = errors.New("unsupported communications query")
				}
			}
		}
		if route == "costs-sessions" {
			// Only the window and the page; the audit CHECK for this route allows 31 days.
			for key := range values {
				if key != "from" && key != "to" && key != "limit" && key != "offset" {
					parseErr = errors.New("unsupported costs query")
				}
			}
		}
		var orderStatus, creditGrant, planCode, productKind, timeBasis, orderID string
		if route == "revenue" || route == "revenue-orders" {
			var ferr error
			if planCode, productKind, ferr = takePlanFilters(values); ferr != nil {
				parseErr = ferr
			}
		}
		if route == "revenue-orders" {
			// Validate route-specific enum filters before passing the remaining keys to the shared parser.
			for _, key := range []string{"order_status", "credit_grant", "time_basis", "order_id"} {
				if vs, present := values[key]; present && (len(vs) != 1 || vs[0] == "") {
					parseErr = errors.New("repeated or empty revenue orders filter")
				}
			}
			orderStatus, creditGrant = values.Get("order_status"), values.Get("credit_grant")
			timeBasis = values.Get("time_basis")
			values.Del("order_status")
			values.Del("credit_grant")
			values.Del("time_basis")
			if raw := values.Get("order_id"); raw != "" {
				var ok bool
				orderID, ok = canonicalUUID(raw)
				if !ok {
					parseErr = errors.New("invalid revenue order ID")
				}
			}
			values.Del("order_id")
			if !revenueOrderStatuses[orderStatus] || !revenueOrderGrants[creditGrant] || (timeBasis != "" && timeBasis != "created_at" && timeBasis != "paid_at") {
				parseErr = errors.New("unsupported revenue orders filter")
			}
		}
		bq, err = parseBusinessQuery(values, now)
		bq.OrderStatus, bq.CreditGrant = orderStatus, creditGrant
		bq.TimeBasis, bq.OrderID = timeBasis, orderID
		bq.PlanCode, bq.ProductKind = planCode, productKind
		if route == "revenue" && planCode != "" {
			// plan_code is the documented name of the existing plan filter; naming both with different values is an error.
			if bq.Plan != "" && bq.Plan != planCode {
				err = errors.New("plan and plan_code differ")
			}
			bq.Plan = planCode
		}
		if err == nil && route == "costs-sessions" && bq.To.Sub(bq.From) > costMaxWindow {
			err = errors.New("costs window exceeds 31 days")
		}
		if err == nil && route != "users" && (bq.AccountKind != "" || bq.OrganizationKind != "" || bq.OperatingScale != "") {
			err = errors.New("unsupported route classification filter")
		}
		if err == nil && (((route == "revenue" && (bq.Search != "" || bq.State != "")) ||
			(route == "revenue-orders" && (bq.Search != "" || bq.State != "" || bq.Plan != ""))) ||
			(route == "audit-security" && (bq.Search != "" || bq.State != "" || bq.Plan != ""))) {
			err = errors.New("unsupported route filter")
		}
		// Audit stores only normalized scope, never customer search or filters.
		q = query{From: bq.From, To: bq.To, Limit: bq.Limit, Offset: bq.Offset}
	}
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
	if route != "dashboard" {
		bq.ObservedAt = now
		var result any
		switch route {
		case "overview":
			result, err = h.repo.AdminOverview(ctx, bq)
		case "users":
			var users AdminUsersResult
			users, err = h.repo.AdminUsers(ctx, bq)
			if err == nil {
				h.enrichUsersWithAnalytics(ctx, &users, bq)
			}
			result = users
		case "revenue":
			result, err = h.repo.AdminRevenue(ctx, bq)
		case "merchants":
			result, err = h.repo.AdminMerchants(ctx, bq)
		case "audit-security":
			result, err = h.repo.AdminAuditSecurity(ctx, bq)
		case "revenue-orders":
			if reader, ok := h.repo.(revenueOrdersReader); ok {
				var orders AdminRevenueOrdersResult
				orders, err = reader.AdminRevenueOrders(ctx, bq)
				if bq.TimeBasis == "paid_at" {
					orders.TimeBasis = bq.TimeBasis
				}
				result = orders
			} else {
				err = errors.New("revenue orders reader unavailable")
			}
		case "costs-sessions":
			if reader, ok := h.repo.(costsReader); ok {
				var data sessionCostData
				if data, err = reader.AdminSessionCosts(ctx, bq); err == nil {
					result = computeSessionCosts(data, h.cfg.CostRates, bq)
				}
			} else {
				err = errors.New("costs reader unavailable")
			}
		case "operations-communications":
			if reader, ok := h.repo.(communicationsReader); ok {
				result, err = reader.AdminCommunications(ctx, bq)
			} else {
				err = errors.New("communications reader unavailable")
			}
		default:
			err = errors.New("unsupported business route")
		}
		if err != nil {
			_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "unavailable", Query: &q})
			writeError(w, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
			return
		}
		writeJSON(w, 200, result)
		return
	}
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

// dummyFor returns a dummy hash with the same bcrypt cost as the hash a real login would be checked against
// (a changed password may have a higher cost than the environment hash the startup dummy was made from).
func (h *handler) dummyFor(active []byte) []byte {
	cost, err := bcrypt.Cost(active)
	if err != nil {
		return h.dummy
	}
	h.dummyMu.Lock()
	defer h.dummyMu.Unlock()
	if d, ok := h.dummies[cost]; ok {
		return d
	}
	d, err := bcrypt.GenerateFromPassword([]byte("livento-dummy-password"), cost)
	if err != nil {
		return h.dummy
	}
	if h.dummies == nil {
		h.dummies = map[int][]byte{}
	}
	h.dummies[cost] = d
	return d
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
	hash, _, err := h.activeLoginHash(r.Context())
	if err != nil {
		if aerr := h.auditBounded(r.Context(), r, auditRecord{Route: "unknown", Outcome: "unavailable"}); aerr != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 503, "PLATFORM_ADMIN_LOGIN_UNAVAILABLE")
		return
	}
	emailOK := subtle.ConstantTimeCompare([]byte(strings.ToLower(strings.TrimSpace(body.Email))), []byte(h.cfg.LoginEmail)) == 1
	if !emailOK {
		hash = h.dummyFor(hash)
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(body.Password)) != nil || !emailOK {
		if err := h.auditBounded(r.Context(), r, auditRecord{Route: "unknown", Outcome: "denied"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 401, "PLATFORM_ADMIN_LOGIN_FAILED")
		return
	}
	// The session is durable before the success audit and before the token leaves.
	token, session, err := startSession(r.Context(), h.sessionStore(), h.cfg, h.cfg.LoginSubject, 15*time.Minute, now)
	if err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_SESSION_UNAVAILABLE")
		return
	}
	if err := h.audit(r.Context(), auditRecord{Subject: h.cfg.LoginSubject, Route: "unknown", Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	h.loginSucceeded()
	writeJSON(w, 200, map[string]any{"access_token": token, "expires_at": session.ExpiresAt})
}
