package main

// Team access to the manual photo/video orders (Group 2). customer-service owns the orders; this file only authenticates
// the operator (shared team grant LIVENTO_PLATFORM_ADMIN_MEDIA_ORDERS_SUBJECTS), writes the access log BEFORE forwarding
// (fail closed), forwards the request over the private network with the operator's token and the internal secret, and
// relays the owner's answer. The owner re-verifies the token, the session and the grant, so this is not a trust boundary.

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	mediaOrdersPrefix    = adminPrefix + "media-orders"
	mediaOrdersReadRoute = "media-orders"
	mediaOrdersCmdRoute  = "media-order-commands"
	mediaOrdersBodyMax   = 64 << 10
	mediaOrdersReplyMax  = 4 << 20
)

var mediaOrderActions = map[string]bool{"claim": true, "needs-info": true, "result-uploads": true, "results": true, "deliver": true, "fix-decision": true, "refund": true}

// mediaOrdersTarget validates the shape of the path and returns the owner's path suffix. ok is false for anything else.
func mediaOrdersTarget(path, method string) (suffix string, ok bool) {
	rest := strings.TrimPrefix(path, mediaOrdersPrefix)
	if rest == path {
		return "", false
	}
	if rest == "" || rest == "/" {
		return "", method == http.MethodGet
	}
	parts := strings.Split(strings.TrimPrefix(rest, "/"), "/")
	if !strings.HasPrefix(rest, "/") || !safeSubject(parts[0]) {
		return "", false
	}
	switch {
	case len(parts) == 1:
		return "/" + parts[0], method == http.MethodGet
	case len(parts) == 2 && parts[1] == "notes": // internal team notes: list (GET) and add (POST)
		return "/" + strings.Join(parts, "/"), method == http.MethodGet || method == http.MethodPost
	case len(parts) == 2 && mediaOrderActions[parts[1]]:
		return "/" + strings.Join(parts, "/"), method == http.MethodPost
	case len(parts) == 4 && parts[1] == "files" && safeSubject(parts[2]) && parts[3] == "download":
		return "/" + strings.Join(parts, "/"), method == http.MethodGet
	}
	return "", false
}

// mediaOrdersRouteOf classifies the path for the access log: reads are `media-orders`, every write `media-order-commands`.
func mediaOrdersRouteOf(path, method string) string {
	if path != mediaOrdersPrefix && !strings.HasPrefix(path, mediaOrdersPrefix+"/") {
		return ""
	}
	if method == http.MethodGet {
		return mediaOrdersReadRoute
	}
	return mediaOrdersCmdRoute
}

func (h *handler) mediaOrdersAPI(w http.ResponseWriter, r *http.Request, subject, route string) {
	auditAndFail := func(outcome string, status int, code string) {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: outcome}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, status, code)
	}
	if !h.cfg.MediaOrderSubjects[subject] {
		auditAndFail("denied", 403, "PLATFORM_ADMIN_INSUFFICIENT_SCOPE")
		return
	}
	suffix, ok := mediaOrdersTarget(r.URL.Path, r.Method)
	if !ok || (r.URL.RawQuery != "" && !(r.Method == http.MethodGet && suffix == "")) {
		auditAndFail("invalid_request", 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	var body []byte
	if r.Method == http.MethodPost {
		var err error
		if body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, mediaOrdersBodyMax)); err != nil {
			auditAndFail("invalid_request", 400, "PLATFORM_ADMIN_INVALID_REQUEST")
			return
		}
	}
	origin, err := normalizeOwnerBaseURL(h.cfg.CustomerBaseURL, "media-orders", h.cfg.Production)
	if h.cfg.CustomerBaseURL == "" || len(h.cfg.InternalServiceSecret) < 32 || err != nil {
		auditAndFail("unavailable", 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	// The access is durable before anything is forwarded.
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	target := origin + "/internal/v1/admin/media-orders" + suffix
	if suffix == "" {
		target += "/"
	}
	if r.URL.RawQuery != "" {
		if _, err := url.ParseQuery(r.URL.RawQuery); err != nil {
			writeError(w, 400, "PLATFORM_ADMIN_INVALID_REQUEST")
			return
		}
		target += "?" + r.URL.RawQuery
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(body))
	if err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	req.Header.Set("Authorization", r.Header.Get("Authorization"))
	req.Header.Set("X-Livento-Internal-Secret", h.cfg.InternalServiceSecret)
	req.Header.Set("Content-Type", "application/json")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, mediaOrdersReplyMax+1))
	if err != nil || len(raw) > mediaOrdersReplyMax {
		writeError(w, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
		return
	}
	switch resp.StatusCode {
	case 200, 201, 400, 404, 409, 410, 422:
		// The owner's JSON (success envelope or {error:{code,message}}) is relayed unchanged.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(raw)
	case 401, 403:
		writeError(w, 403, "PLATFORM_ADMIN_FORBIDDEN")
	default:
		writeError(w, 503, "PLATFORM_ADMIN_OWNER_UNAVAILABLE")
	}
}
