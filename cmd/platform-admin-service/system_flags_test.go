package main

import (
	"strings"
	"testing"
	"time"
)

func TestSystemFlagsReadOnlyAndNoSecrets(t *testing.T) {
	c := testConfig()
	c.StreamSecret, c.StreamBaseURL = "super-secret-value", "http://stream.internal"
	repo := &stubRepository{}
	h := newHandler(c, repo, time.Now)
	w := request(h, "GET", adminPrefix+"system-flags", adminToken(t, c))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"live_sessions"`) || !strings.Contains(w.Body.String(), `"editable":false`) {
		t.Fatalf("unexpected %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "super-secret-value") || strings.Contains(w.Body.String(), "stream.internal") {
		t.Fatal("secret or address leaked")
	}
	if n := len(repo.audits); n == 0 || repo.audits[n-1].Route != "authoring-settings" || repo.audits[n-1].Outcome != "allowed" {
		t.Fatalf("audit missing: %+v", repo.audits)
	}
	if w := request(h, "POST", adminPrefix+"system-flags", adminToken(t, c)); w.Code != 404 {
		t.Fatalf("write must not exist, got %d", w.Code)
	}
	if w := request(h, "GET", adminPrefix+"system-flags", ""); w.Code == 200 {
		t.Fatal("anonymous must be refused")
	}
}
