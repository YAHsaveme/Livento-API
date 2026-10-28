package main

// Platform administrator view of live sessions that have not finished, and a "force end" for the ones that are stuck.
// Nothing here touches session data: both calls go to the owning stream-service over its private network with the
// internal secret, and the end is the same emergency stop a merchant would use (runtime, egress and credits are settled
// by stream-service). Enabled only when both LIVENTO_PLATFORM_ADMIN_STREAM_BASE_URL and _STREAM_SECRET are set.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	liveSessionsPrefix = adminPrefix + "live-sessions"
	liveSessionsRoute  = "live-sessions"
	sessionCmdRoute    = "session-commands"
	liveSessionBodyMax = 4 << 10
)

// liveSessionsRouteOf maps a path to its audit route: the list is `live-sessions`, every write `session-commands`.
func liveSessionsRouteOf(path, method string) string {
	if path != liveSessionsPrefix && !strings.HasPrefix(path, liveSessionsPrefix+"/") {
		return ""
	}
	if method == http.MethodGet {
		return liveSessionsRoute
	}
	return sessionCmdRoute
}

type liveSessionView struct {
	ID        string    `json:"id"`
	TenantID  string    `json:"tenant_id"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (h *handler) streamEnabled() bool {
	return h.cfg.StreamBaseURL != "" && h.cfg.StreamSecret != ""
}

// streamCall sends one bounded request to stream-service and returns the status and (small) body.
func (h *handler) streamCall(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	origin, err := normalizeOwnerBaseURL(h.cfg.StreamBaseURL, "stream-admin", h.cfg.Production)
	if err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, origin+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-Livento-Internal-Secret", h.cfg.StreamSecret)
	req.Header.Set("Content-Type", "application/json")
	return boundedDo(req, 8*time.Second)
}

// boundedDo sends a prepared request without proxy or redirects, within the given overall timeout, and reads at most 256 KiB of the answer.
func boundedDo(req *http.Request, timeout time.Duration) (int, []byte, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	return resp.StatusCode, raw, err
}

func (h *handler) liveSessionsAPI(w http.ResponseWriter, r *http.Request, subject, route string) {
	if !h.streamEnabled() {
		writeError(w, 404, "LIVE_SESSIONS_UNAVAILABLE")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, liveSessionsPrefix), "/")
	tenant, session, action := "", "", ""
	if parts := strings.Split(rest, "/"); rest != "" {
		if len(parts) != 3 {
			parts = nil
		}
		if parts != nil {
			tenant, session, action = parts[0], parts[1], parts[2]
		}
	}
	list := rest == "" && r.Method == http.MethodGet && r.URL.RawQuery == ""
	end := action == "force-end" && r.Method == http.MethodPost && r.URL.RawQuery == ""
	if !list && !end {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	// Validate before the audit so a malformed request is recorded as such, then fail closed: the access is durable first.
	var payload []byte
	valid := true
	if end {
		var in struct {
			Reason string `json:"reason"`
		}
		decoded := decodeStrictLimit(w, r, &in, liveSessionBodyMax)
		in.Reason = strings.TrimSpace(in.Reason)
		var ok1, ok2 bool
		tenant, ok1 = canonicalUUID(tenant)
		session, ok2 = canonicalUUID(session)
		valid = decoded && ok1 && ok2 && validReason(in.Reason)
		payload, _ = json.Marshal(map[string]string{"reason": in.Reason})
		tenant, session = strings.ToLower(tenant), strings.ToLower(session)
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
		writeError(w, 400, "LIVE_SESSION_INVALID")
		return
	}
	if list {
		h.listLiveSessions(w, r)
		return
	}
	status, raw, err := h.streamCall(r.Context(), http.MethodPost, "/internal/ai/admin/sessions/"+tenant+"/"+session+"/force-end", payload)
	switch {
	case err != nil || status == 401 || status == 403 || status >= 500:
		writeError(w, 503, "LIVE_SESSIONS_UNAVAILABLE")
	case status == 404:
		writeError(w, 404, "LIVE_SESSION_NOT_FOUND")
	case status == 409:
		var env struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &env) == nil && env.Error.Code == "SESSION_STILL_RUNNING" {
			writeError(w, 409, "LIVE_SESSION_STILL_RUNNING")
			return
		}
		writeError(w, 409, "LIVE_SESSION_ALREADY_ENDED")
	case status == 400:
		writeError(w, 400, "LIVE_SESSION_INVALID")
	case status == 200:
		var env struct {
			Data struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"data"`
		}
		out := &env.Data
		if json.Unmarshal(raw, &env) != nil || out.ID == "" {
			writeError(w, 503, "LIVE_SESSIONS_UNAVAILABLE")
			return
		}
		writeJSON(w, 200, out)
	default:
		writeError(w, 503, "LIVE_SESSIONS_UNAVAILABLE")
	}
}

func (h *handler) listLiveSessions(w http.ResponseWriter, r *http.Request) {
	status, raw, err := h.streamCall(r.Context(), http.MethodGet, "/internal/ai/admin/open-sessions", nil)
	var env struct {
		Data struct {
			Sessions []liveSessionView `json:"sessions"`
		} `json:"data"`
	}
	if err != nil || status != 200 || json.Unmarshal(raw, &env) != nil {
		writeError(w, 503, "LIVE_SESSIONS_UNAVAILABLE")
		return
	}
	if env.Data.Sessions == nil {
		env.Data.Sessions = []liveSessionView{}
	}
	writeJSON(w, 200, env.Data)
}
