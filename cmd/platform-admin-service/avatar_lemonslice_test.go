package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const lsAgentOK = "agent_0123456789abcdef"

func lemonSliceTestHandler(t *testing.T, upstream http.Handler, key string) (*handler, *memAvatarRepo, adminConfig) {
	t.Helper()
	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)
	c := testConfig()
	c.AvatarEnabled = true
	c.AvatarAssetHosts = []string{"cdn.example.test"}
	c.LemonSliceAPIKey = key
	c.LemonSliceAPIBase = srv.URL
	repo := &memAvatarRepo{}
	return newHandler(c, repo, time.Now), repo, c
}

func lemonSliceList(agents ...map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agents" || r.Header.Get("X-API-Key") != "ls-secret" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"agents": agents})
	})
}

func TestLemonSliceLookupReturnsNameAndAllowedImage(t *testing.T) {
	h, repo, c := lemonSliceTestHandler(t, lemonSliceList(
		map[string]string{"agent_id": lsAgentOK, "name": " Cô Mai ", "image_url": "https://cdn.example.test/a/mai.png"},
		map[string]string{"agent_id": "agent_aaaaaaaaaaaaaaaa", "name": "Ngoài danh sách", "image_url": "https://elsewhere.example.test/x.png"},
	), "ls-secret")
	path := avatarsPrefix + "/" + lemonSliceAgentAction + "?agent_id="

	w := sendAvatar(h, "GET", path+lsAgentOK, adminToken(t, c), "", "")
	var out struct {
		AgentID, Name, ImageURL string
		Allowed                 bool
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || w.Code != 200 {
		t.Fatalf("lookup: %d %s", w.Code, w.Body)
	}
	out.AgentID, _ = raw["agent_id"].(string)
	out.Name, _ = raw["name"].(string)
	out.ImageURL, _ = raw["image_url"].(string)
	out.Allowed, _ = raw["image_host_allowed"].(bool)
	if out.AgentID != lsAgentOK || out.Name != "Cô Mai" || out.ImageURL != "https://cdn.example.test/a/mai.png" || !out.Allowed {
		t.Fatalf("unexpected lookup: %v", raw)
	}

	// An image on a host that is not on the allowlist is never handed back.
	w = sendAvatar(h, "GET", path+"agent_aaaaaaaaaaaaaaaa", adminToken(t, c), "", "")
	_ = json.Unmarshal(w.Body.Bytes(), &raw)
	if w.Code != 200 || raw["image_url"] != "" || raw["image_host_allowed"] != false {
		t.Fatalf("disallowed host must not return the image: %d %v", w.Code, raw)
	}
	if repo.calls != 0 {
		t.Fatal("a lookup must not touch the avatar repository")
	}
}

func TestLemonSliceLookupRejectsBadInputAndHandlesFailures(t *testing.T) {
	h, _, c := lemonSliceTestHandler(t, lemonSliceList(), "ls-secret")
	path := avatarsPrefix + "/" + lemonSliceAgentAction
	for _, q := range []string{"", "?agent_id=", "?agent_id=agent_xyz", "?agent_id=" + lsAgentOK + "&x=1", "?agent_id=AGENT_0123456789ABCDEF"} {
		if w := sendAvatar(h, "GET", path+q, adminToken(t, c), "", ""); w.Code != 400 {
			t.Fatalf("%q must be 400, got %d %s", q, w.Code, w.Body)
		}
	}
	if w := sendAvatar(h, "GET", path+"?agent_id="+lsAgentOK, adminToken(t, c), "", ""); w.Code != 404 {
		t.Fatalf("unknown agent must be 404: %d", w.Code)
	}
	if w := sendAvatar(h, "POST", path+"?agent_id="+lsAgentOK, adminToken(t, c), avatarKey1, "{}"); w.Code == 200 {
		t.Fatal("only GET is allowed")
	}

	// No key configured: the feature is simply unavailable (the rest of the avatar admin keeps working).
	h2, _, c2 := lemonSliceTestHandler(t, lemonSliceList(), "")
	if w := sendAvatar(h2, "GET", path+"?agent_id="+lsAgentOK, adminToken(t, c2), "", ""); w.Code != 404 {
		t.Fatalf("no key must be 404: %d %s", w.Code, w.Body)
	}

	// Upstream failure is a 503 that never echoes the upstream body.
	h3, _, c3 := lemonSliceTestHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom ls-secret", 500) }), "ls-secret")
	w := sendAvatar(h3, "GET", path+"?agent_id="+lsAgentOK, adminToken(t, c3), "", "")
	if w.Code != 503 || containsAny(w.Body.String(), "boom", "ls-secret") {
		t.Fatalf("upstream error must be a bare 503: %d %s", w.Code, w.Body)
	}
}

func TestLemonSliceLookupNeverFollowsRedirectsWithTheKey(t *testing.T) {
	leaked := false
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "" {
			leaked = true
		}
	}))
	t.Cleanup(other.Close)
	h, _, c := lemonSliceTestHandler(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/agents", http.StatusFound)
	}), "ls-secret")
	w := sendAvatar(h, "GET", avatarsPrefix+"/"+lemonSliceAgentAction+"?agent_id="+lsAgentOK, adminToken(t, c), "", "")
	if leaked || w.Code != 503 {
		t.Fatalf("redirect must not be followed: leaked=%v code=%d", leaked, w.Code)
	}
}

func containsAny(s string, needles ...string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(s, n) {
			return true
		}
	}
	return false
}
