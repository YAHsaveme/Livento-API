package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/livento/livento/pkg/admincommand"
	"io"
	"net/http"
	"time"
)

type profileCommand struct {
	AccountKind      string `json:"account_kind"`
	OrganizationKind string `json:"organization_kind"`
	OperatingScale   string `json:"operating_scale"`
	Provenance       string `json:"provenance"`
	ExpectedVersion  *int64 `json:"expected_version"`
	Purpose          string `json:"purpose"`
}
type stateCommand struct {
	Active            *bool      `json:"active"`
	ExpectedUpdatedAt *time.Time `json:"expected_updated_at"`
	Purpose           string     `json:"purpose"`
}
type stateCommandResult struct {
	Active    *bool      `json:"active"`
	UpdatedAt *time.Time `json:"updated_at"`
}

func (h *handler) serveCustomerCommand(w http.ResponseWriter, r *http.Request, subject, route string) {
	id, _, _ := customerTarget(r.URL.Path)
	key := r.Header.Get("Idempotency-Key")
	var in any
	valid := safeSubject(id) && safeSubject(key) && r.URL.RawQuery == ""
	base, path := h.cfg.CustomerBaseURL, "/internal/v1/admin/workspaces/"+id+"/business-profile"
	if route == "customer-profile" {
		body := profileCommand{}
		if admincommand.Decode(w, r, &body) != nil {
			valid = false
		}
		in = body
		if body.ExpectedVersion == nil || *body.ExpectedVersion < 0 || body.Purpose != "classification_review" || !validProfileFields(body.AccountKind, body.OrganizationKind, body.OperatingScale, body.Provenance) {
			valid = false
		}
	} else {
		base, path = h.cfg.AuthBaseURL, "/internal/v1/admin/users/"+id+"/state"
		body := stateCommand{}
		if admincommand.Decode(w, r, &body) != nil {
			valid = false
		}
		in = body
		if body.Active == nil || body.ExpectedUpdatedAt == nil || body.ExpectedUpdatedAt.IsZero() || (body.Purpose != "account_security" && body.Purpose != "customer_request" && body.Purpose != "policy_violation") {
			valid = false
		}
	}
	outcome := "allowed"
	if !valid {
		outcome = "invalid_request"
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: outcome}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if !valid {
		writeError(w, 400, "PLATFORM_ADMIN_INVALID_REQUEST")
		return
	}
	if len(h.cfg.InternalServiceSecret) < 32 {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	origin, err := normalizeOwnerBaseURL(base, route, h.cfg.Production)
	if err != nil {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	payload, err := json.Marshal(in)
	if err != nil {
		h.customerFailure(w, r, subject, route, 400, "PLATFORM_ADMIN_INVALID_REQUEST")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", origin+path, bytes.NewReader(payload))
	if err != nil {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", h.cfg.InternalServiceSecret)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		status := resp.StatusCode
		switch status {
		case 400, 401, 403, 404, 409:
		default:
			status = 503
		}
		code := "PLATFORM_ADMIN_OWNER_UNAVAILABLE"
		if status == 409 {
			code = "PLATFORM_ADMIN_COMMAND_CONFLICT"
		}
		if status == 400 {
			code = "PLATFORM_ADMIN_INVALID_REQUEST"
		}
		if status == 404 {
			code = "PLATFORM_ADMIN_CUSTOMER_UNAVAILABLE"
		}
		if status == 401 || status == 403 {
			code = "PLATFORM_ADMIN_FORBIDDEN"
		}
		h.customerFailure(w, r, subject, route, status, code)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(raw) > 4096 {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	var out any
	if route == "customer-profile" {
		p := businessProfile{}
		err = strictCommandResult(raw, &p)
		if err == nil && (!validProfileFields(p.AccountKind, p.OrganizationKind, p.OperatingScale, p.Provenance) || p.Version < 1 || p.UpdatedAt == nil) {
			err = admincommand.ErrInvalid
		}
		out = p
	} else {
		p := stateCommandResult{}
		err = strictCommandResult(raw, &p)
		if err == nil && (p.Active == nil || p.UpdatedAt == nil) {
			err = admincommand.ErrInvalid
		}
		out = p
	}
	if err != nil {
		h.customerFailure(w, r, subject, route, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, out)
}

// Record the bounded final outcome even if the caller/owner context timed out.
// h.audit supplies an independent two-second persistence deadline. Successful
// mutations remain evidenced by the owning service's immutable receipt.
func (h *handler) customerFailure(w http.ResponseWriter, r *http.Request, subject, route string, status int, code string) {
	outcome := "unavailable"
	switch status {
	case 401, 403:
		outcome = "denied"
	case 400, 404, 409:
		outcome = "invalid_request"
	}
	if err := h.audit(context.WithoutCancel(r.Context()), auditRecord{Subject: subject, Route: route, Outcome: outcome}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	writeError(w, status, code)
}
func strictCommandResult(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return err
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return admincommand.ErrInvalid
	}
	return nil
}
func validProfileFields(account, organization, scale, provenance string) bool {
	if account == "" || organization == "" || scale == "" || provenance == "" || !classificationFilter(account, "individual", "organization", "unknown") || !classificationFilter(organization, "retail_shop", "business", "other", "unknown") || !classificationFilter(scale, "solo", "micro", "small", "medium", "large", "enterprise", "unknown") || !classificationFilter(provenance, "self_declared", "operator_verified", "imported_verified", "unknown") {
		return false
	}
	return (account == "organization" || organization == "unknown") && (account != "unknown" || scale == "unknown") && (provenance != "unknown" || (account == "unknown" && organization == "unknown" && scale == "unknown"))
}
