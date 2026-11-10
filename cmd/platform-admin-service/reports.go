package main

// Group 3B admin endpoints: paid revenue by plan, estimated cost per tenant and plan, rate-card coverage, audit rows and the
// operator order commands (cancel / manual refund). Dispatched from handler.go through reportsRouteOf / reportsAPI only.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	revenuePlansRoute = "revenue-plans"
	costsTenantsRoute = "costs-tenants"
	costsRatesRoute   = "costs-rates"
	auditRowsRoute    = "audit-rows"
	orderCmdRoute     = "order-commands"
)

var (
	orderCmdPath  = regexp.MustCompile(`^/orders/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/(cancel|refund)$`)
	routeNameRE   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	productKinds  = map[string]bool{"": true, "plan": true, "topup": true}
	auditOutcomes = map[string]bool{"": true, "allowed": true, "denied": true, "invalid_request": true, "rate_limited": true, "unavailable": true, "denied_summary": true}
)

// reportsRouteOf maps a path to its audit route ("" = not a Group 3B path).
func reportsRouteOf(path, method string) string {
	if !strings.HasPrefix(path, adminPrefix) {
		return ""
	}
	rest := strings.TrimPrefix(path, adminPrefix)
	switch rest {
	case "revenue/plans":
		return revenuePlansRoute
	case "costs/tenants":
		return costsTenantsRoute
	case "costs/rates":
		return costsRatesRoute
	case "audit/rows":
		return auditRowsRoute
	}
	if orderCmdPath.MatchString("/" + rest) {
		return orderCmdRoute
	}
	return ""
}

// takePlanFilters removes and validates the plan_code / product_kind filters shared by revenue, revenue/orders and revenue/plans.
func takePlanFilters(values url.Values) (planCode, kind string, err error) {
	for _, key := range []string{"plan_code", "product_kind"} {
		if vs, present := values[key]; present && (len(vs) != 1 || vs[0] == "") {
			err = errors.New("repeated or empty filter")
		}
	}
	planCode, kind = values.Get("plan_code"), values.Get("product_kind")
	values.Del("plan_code")
	values.Del("product_kind")
	if !productKinds[kind] || len(planCode) > 120 || strings.ContainsAny(planCode, "\x00\x01") {
		err = errors.New("unsupported plan filter")
	}
	return
}

func (h *handler) reportsAPI(w http.ResponseWriter, r *http.Request, subject, route string, now time.Time) {
	if route == orderCmdRoute {
		h.orderCommand(w, r, subject)
		return
	}
	if r.Method != http.MethodGet {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"})
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	reader, ok := h.repo.(reportsReader)
	values, parseErr := url.ParseQuery(r.URL.RawQuery)
	var bq businessQuery
	var arq auditRowsQuery
	switch route {
	case auditRowsRoute:
		arq, parseErr = parseAuditRows(values, now, parseErr)
	default:
		bq, parseErr = parseReportWindow(values, route, now, parseErr)
	}
	if parseErr != nil {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 400, "PLATFORM_ADMIN_INVALID_QUERY")
		return
	}
	// Fail closed: the normalized scope is durable before anything is read.
	var scope *query
	if route != auditRowsRoute {
		scope = &query{From: bq.From, To: bq.To, Limit: bq.Limit, Offset: bq.Offset}
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "allowed", Query: scope}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var result any
	var err error
	if !ok {
		err = errors.New("reports reader unavailable")
	} else {
		bq.ObservedAt = now
		switch route {
		case revenuePlansRoute:
			result, err = reader.AdminRevenuePlans(ctx, bq)
		case costsTenantsRoute:
			var data tenantCostData
			if data, err = reader.AdminTenantCostData(ctx, bq); err == nil {
				result = computeTenantCosts(data, h.cfg.CostRates, bq)
			}
		case costsRatesRoute:
			var usage []rateUsage
			if usage, err = reader.AdminCostRateUsage(ctx, bq); err == nil {
				result = computeRateCoverage(usage, h.cfg.CostRates, bq)
			}
		case auditRowsRoute:
			result, err = reader.AdminAuditRows(ctx, arq)
		}
	}
	if err != nil {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "unavailable", Query: scope})
		writeError(w, 503, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, result)
}

// parseReportWindow validates the window of revenue/plans (up to 366 days, like revenue) and costs/* (31 days, like costs/sessions).
func parseReportWindow(values url.Values, route string, now time.Time, prior error) (businessQuery, error) {
	planCode, kind := "", ""
	var err error
	if route == revenuePlansRoute {
		planCode, kind, err = takePlanFilters(values)
	}
	for key := range values {
		switch key {
		case "from", "to":
		case "limit", "offset":
			if route != costsTenantsRoute {
				err = errors.New("unsupported report query")
			}
		default:
			err = errors.New("unsupported report query")
		}
	}
	bq, perr := parseBusinessQuery(values, now)
	bq.PlanCode, bq.ProductKind = planCode, kind
	if route != revenuePlansRoute && bq.To.Sub(bq.From) > costMaxWindow {
		perr = errors.New("costs window exceeds 31 days")
	}
	return bq, errors.Join(prior, err, perr)
}

func parseAuditRows(values url.Values, now time.Time, prior error) (auditRowsQuery, error) {
	q := auditRowsQuery{To: now.UTC(), Limit: 25}
	err := prior
	for k, v := range values {
		if len(v) != 1 || v[0] == "" {
			err = errors.Join(err, errors.New("repeated or empty filter"))
			continue
		}
		switch k {
		case "from", "to", "operator", "subject_id", "route", "outcome", "limit", "offset":
		default:
			err = errors.Join(err, errors.New("unsupported audit filter"))
		}
	}
	var perr error
	if s := values.Get("to"); s != "" {
		q.To, perr = time.Parse(time.RFC3339Nano, s)
		err = errors.Join(err, perr)
	}
	q.From = q.To.Add(-24 * time.Hour)
	if s := values.Get("from"); s != "" {
		q.From, perr = time.Parse(time.RFC3339Nano, s)
		err = errors.Join(err, perr)
	}
	for key, dst := range map[string]*int{"limit": &q.Limit, "offset": &q.Offset} {
		if s := values.Get(key); s != "" {
			n, e := strconv.Atoi(s)
			*dst = n
			err = errors.Join(err, e)
		}
	}
	q.Operator, q.Route, q.Outcome = values.Get("operator"), values.Get("route"), values.Get("outcome")
	if s := values.Get("subject_id"); s != "" {
		if q.Operator != "" && q.Operator != s {
			err = errors.Join(err, errors.New("operator and subject_id differ"))
		}
		q.Operator = s
	}
	q.From, q.To = q.From.UTC().Truncate(time.Microsecond), q.To.UTC().Truncate(time.Microsecond)
	if (q.Operator != "" && !safeSubject(q.Operator)) || (q.Route != "" && !routeNameRE.MatchString(q.Route)) || !auditOutcomes[q.Outcome] ||
		!q.To.After(q.From) || q.To.Sub(q.From) > 366*24*time.Hour || q.To.After(now.UTC().Add(time.Minute)) ||
		q.Limit < 1 || q.Limit > 100 || q.Offset < 0 || q.Offset > 10000 {
		err = errors.Join(err, errors.New("audit query exceeds bounds"))
	}
	return q, err
}

// ---- order commands -------------------------------------------------------------------------------------------

func (h *handler) orderCommandsEnabled() bool {
	return h.cfg.CustomerBaseURL != "" && len(h.cfg.InternalServiceSecret) >= 32
}

type orderCommandInput struct {
	AmountVND         *int64  `json:"amount_vnd"`
	Reason            string  `json:"reason"`
	ProviderReference *string `json:"provider_reference"`
	// AcknowledgeUsedUnits (refund only) overrides REFUND_UNITS_ALREADY_USED and needs a reason of at least 10 characters.
	AcknowledgeUsedUnits *bool `json:"acknowledge_used_units"`
}

func (h *handler) orderCommand(w http.ResponseWriter, r *http.Request, subject string) {
	if !h.orderCommandsEnabled() {
		writeError(w, 404, "ORDER_COMMANDS_UNAVAILABLE")
		return
	}
	m := orderCmdPath.FindStringSubmatch(strings.TrimPrefix(r.URL.Path, strings.TrimSuffix(adminPrefix, "/")))
	valid := m != nil && r.Method == http.MethodPost && r.URL.RawQuery == ""
	var in orderCommandInput
	if valid {
		valid = decodeStrictLimit(w, r, &in, 4<<10)
	}
	if valid {
		reason := strings.TrimSpace(in.Reason)
		valid = reason != "" && len([]rune(reason)) <= 200 && !strings.ContainsFunc(reason, func(c rune) bool { return c < 0x20 || c == 0x7f })
		if m[2] == "refund" {
			valid = valid && (in.AcknowledgeUsedUnits == nil || !*in.AcknowledgeUsedUnits || len([]rune(reason)) >= 10)
			valid = valid && in.AmountVND != nil && *in.AmountVND >= 1 && *in.AmountVND <= 1_000_000_000_000
			if in.ProviderReference != nil {
				ref := strings.TrimSpace(*in.ProviderReference)
				valid = valid && ref != "" && len([]rune(ref)) <= 120 && !strings.ContainsFunc(ref, func(c rune) bool { return c < 0x20 || c == 0x7f })
			}
		} else {
			valid = valid && in.AmountVND == nil && in.ProviderReference == nil && in.AcknowledgeUsedUnits == nil
		}
		in.Reason = reason
	}
	outcome := "allowed"
	if !valid {
		outcome = "invalid_request"
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: orderCmdRoute, Outcome: outcome}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if !valid {
		writeError(w, 400, "ORDER_COMMAND_INVALID")
		return
	}
	if !h.allowedCreditWrite(subject, h.now().UTC()) {
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
		return
	}
	payload := map[string]any{"reason": in.Reason}
	if m[2] == "refund" {
		payload["amount_vnd"] = *in.AmountVND
		if in.AcknowledgeUsedUnits != nil && *in.AcknowledgeUsedUnits {
			payload["acknowledge_used_units"] = true
		}
		if in.ProviderReference != nil {
			payload["provider_reference"] = strings.TrimSpace(*in.ProviderReference)
		}
	}
	status, code, data := h.customerOrderCall(r.Context(), m[1], m[2], subject, payload)
	if code != "" {
		if status == 409 || status == 422 {
			// The "allowed" row above only says the operator may try; a business refusal gets its own row. Best effort: the refusal itself is the answer.
			_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: orderCmdRoute, Outcome: "denied"})
		}
		writeError(w, status, code)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(data)
}

// customerOrderCall forwards the command to the owning service (customer-service). The operator is the already authenticated
// subject; the secret never leaves this call. It returns (status, errorCode, successBody).
func (h *handler) customerOrderCall(ctx context.Context, orderID, action, subject string, payload map[string]any) (int, string, []byte) {
	origin, err := normalizeOwnerBaseURL(h.cfg.CustomerBaseURL, "customer-profile", h.cfg.Production)
	if err != nil {
		return 503, "ORDER_COMMANDS_UNAVAILABLE", nil
	}
	body, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/internal/v1/admin/orders/"+orderID+"/"+action, bytes.NewReader(body))
	if err != nil {
		return 503, "ORDER_COMMANDS_UNAVAILABLE", nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", h.cfg.InternalServiceSecret)
	req.Header.Set("X-Livento-Operator", subject)
	status, raw, err := boundedDo(req, 15*time.Second)
	if err != nil {
		return 503, "ORDER_COMMANDS_UNAVAILABLE", nil
	}
	var env struct {
		Data  json.RawMessage `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	switch {
	case status == 200 && len(env.Data) > 0:
		return 200, "", env.Data
	case status == 422 && (env.Error.Code == "REFUND_AMOUNT_MUST_EQUAL_ORDER" || env.Error.Code == "REFUND_OVERRIDE_REASON_REQUIRED"):
		return 422, env.Error.Code, nil
	case status == 400:
		return 400, "ORDER_COMMAND_INVALID", nil
	case status == 404:
		return 404, "ORDER_NOT_FOUND", nil
	case status == 409 && (env.Error.Code == "ORDER_NOT_PENDING" || env.Error.Code == "ORDER_NOT_PAID" || env.Error.Code == "ORDER_GRANT_UNSETTLED" || env.Error.Code == "TENANT_LIVE_SESSION_ACTIVE" ||
		env.Error.Code == "REFUND_UNITS_ALREADY_USED" || env.Error.Code == "REFUND_MEDIA_ORDER_OPEN"):
		return 409, env.Error.Code, nil
	case status == 503 && env.Error.Code == "REFUND_CLAWBACK_UNAVAILABLE":
		return 503, env.Error.Code, nil
	}
	return 503, "ORDER_COMMANDS_UNAVAILABLE", nil
}
