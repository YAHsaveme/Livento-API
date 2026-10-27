package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// GET /api/v1/platform-admin/avatars/lemonslice-agent?agent_id=agent_<16 hex>
//
// Reads one agent's name and image from LemonSlice so the avatar admin can register an agent from its id alone. Read-only, audited as
// `avatars`, and the LemonSlice key never leaves this service. The image is only returned when its host is on the avatar asset allowlist.

const lemonSliceAgentAction = "lemonslice-agent"

var lemonSliceAgentRE = regexp.MustCompile(`^agent_[0-9a-f]{16}$`)

// No redirects: the API key header must never follow a redirect to another host.
var lemonSliceClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type lemonSliceAgentInfo struct {
	AgentID string `json:"agent_id"`
	Name    string `json:"name"`
	Image   string `json:"image_url"`
}

func (h *handler) lookupLemonSliceAgent(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	agentID := values.Get("agent_id")
	if err != nil || len(values) != 1 || len(values["agent_id"]) != 1 || !lemonSliceAgentRE.MatchString(agentID) {
		writeAvatarError(w, &avatarErr{Status: 400, Code: "AVATAR_AGENT_ID_INVALID"})
		return
	}
	if h.cfg.LemonSliceAPIKey == "" {
		writeError(w, 404, "AVATAR_LOOKUP_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.cfg.LemonSliceAPIBase+"/agents", nil)
	if err != nil {
		writeError(w, 503, "AVATAR_LOOKUP_UNAVAILABLE")
		return
	}
	req.Header.Set("X-API-Key", h.cfg.LemonSliceAPIKey)
	resp, err := lemonSliceClient.Do(req)
	if err != nil {
		writeError(w, 503, "AVATAR_LOOKUP_UNAVAILABLE")
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != http.StatusOK {
		writeError(w, 503, "AVATAR_LOOKUP_UNAVAILABLE")
		return
	}
	var list struct {
		Agents []lemonSliceAgentInfo `json:"agents"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		writeError(w, 503, "AVATAR_LOOKUP_UNAVAILABLE")
		return
	}
	for _, agent := range list.Agents {
		if agent.AgentID != agentID {
			continue
		}
		image, allowed := "", false
		if u, perr := url.Parse(agent.Image); perr == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" {
			for _, host := range h.cfg.AvatarAssetHosts {
				if strings.EqualFold(u.Hostname(), host) {
					image, allowed = u.String(), true
					break
				}
			}
		}
		writeJSON(w, 200, map[string]any{"agent_id": agent.AgentID, "name": strings.TrimSpace(agent.Name), "image_url": image, "image_host_allowed": allowed})
		return
	}
	writeAvatarError(w, &avatarErr{Status: 404, Code: "AVATAR_AGENT_NOT_FOUND"})
}
