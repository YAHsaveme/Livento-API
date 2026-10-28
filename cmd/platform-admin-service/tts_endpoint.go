package main

// Platform administrator control of the self-host TTS (GPU) address. The Runtime owns the address (Redis) and probes a new one
// before saving it; this file only authenticates the operator, audits, forwards over the private network with the dedicated
// TTS admin secret and maps the answer. Enabled only when both LIVENTO_PLATFORM_ADMIN_RUNTIME_BASE_URL and
// LIVENTO_PLATFORM_ADMIN_TTS_ADMIN_SECRET are set.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode"
)

const (
	ttsEndpointPath    = adminPrefix + "tts-endpoint"
	ttsEndpointRoute   = "tts-endpoint"
	ttsCommandRoute    = "tts-commands"
	ttsEndpointBodyMax = 1 << 10
	ttsAddressMax      = 200
)

// ttsEndpointRouteOf maps the path to its audit route: reading is `tts-endpoint`, every write `tts-commands`.
func ttsEndpointRouteOf(path, method string) string {
	if path != ttsEndpointPath {
		return ""
	}
	if method == http.MethodGet {
		return ttsEndpointRoute
	}
	return ttsCommandRoute
}

type ttsEndpointView struct {
	BaseURL    string  `json:"base_url"`
	Source     string  `json:"source"`
	EnvBaseURL string  `json:"env_base_url"`
	UpdatedBy  *string `json:"updated_by"`
	UpdatedAt  *string `json:"updated_at"`
	Reachable  bool    `json:"reachable"`
}

// ttsCallTimeout covers the Runtime probing the new server (up to ~9 s) and answering; a variable so a test can shorten it.
var ttsCallTimeout = 20 * time.Second

func (h *handler) ttsEndpointEnabled() bool {
	return h.cfg.RuntimeBaseURL != "" && h.cfg.TTSAdminSecret != ""
}

func (h *handler) runtimeTTSCall(ctx context.Context, method, actor string, body []byte) (int, []byte, error) {
	origin, err := normalizeOwnerBaseURL(h.cfg.RuntimeBaseURL, "runtime-tts-admin", h.cfg.Production)
	if err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, ttsCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, origin+"/api/v1/tts/endpoint", bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-Livento-Tts-Admin", h.cfg.TTSAdminSecret)
	req.Header.Set("X-Livento-Actor", actor)
	req.Header.Set("Content-Type", "application/json")
	return boundedDo(req, ttsCallTimeout)
}

// validTTSAddress is only a sanity bound; the Runtime validates the address shape and probes it.
func validTTSAddress(s string) bool {
	if s == "" || len(s) > ttsAddressMax {
		return false
	}
	for _, r := range s {
		if r > unicode.MaxASCII || unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func (h *handler) ttsEndpointAPI(w http.ResponseWriter, r *http.Request, subject, route string) {
	if !h.ttsEndpointEnabled() {
		writeError(w, 404, "TTS_ENDPOINT_UNAVAILABLE")
		return
	}
	method := r.Method
	known := (route == ttsEndpointRoute && method == http.MethodGet) ||
		(route == ttsCommandRoute && (method == http.MethodPut || method == http.MethodDelete))
	if !known || r.URL.RawQuery != "" {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	var payload []byte
	valid := true
	if method == http.MethodPut {
		var in struct {
			BaseURL string `json:"base_url"`
		}
		decoded := decodeStrictLimit(w, r, &in, ttsEndpointBodyMax)
		in.BaseURL = strings.TrimSpace(in.BaseURL)
		valid = decoded && validTTSAddress(in.BaseURL)
		payload, _ = json.Marshal(map[string]string{"base_url": in.BaseURL})
	}
	outcome := "allowed"
	if !valid {
		outcome = "invalid_request"
	}
	// The access is durable before anything is forwarded.
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: outcome}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if !valid {
		writeError(w, 400, "TTS_ENDPOINT_INVALID")
		return
	}
	status, raw, err := h.runtimeTTSCall(r.Context(), method, subject, payload)
	switch {
	case err != nil:
		writeError(w, 503, "TTS_ENDPOINT_UNAVAILABLE")
	case status == 200:
		var view ttsEndpointView
		if json.Unmarshal(raw, &view) != nil || view.BaseURL == "" {
			writeError(w, 503, "TTS_ENDPOINT_UNAVAILABLE")
			return
		}
		writeJSON(w, 200, view)
	case status == 422 || status == 409:
		var env struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &env)
		switch env.Error.Code {
		case "invalid_base_url":
			writeError(w, 422, "TTS_ENDPOINT_INVALID")
		case "tts_unreachable":
			writeError(w, 422, "TTS_ENDPOINT_UNREACHABLE")
		case "tts_not_remote":
			writeError(w, 409, "TTS_ENDPOINT_NOT_REMOTE")
		default:
			writeError(w, 503, "TTS_ENDPOINT_UNAVAILABLE")
		}
	default:
		writeError(w, 503, "TTS_ENDPOINT_UNAVAILABLE")
	}
}
