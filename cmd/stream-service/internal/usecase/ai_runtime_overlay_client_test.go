package usecase

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOverlayClientSendsSecretAndDecodesEnvelope(t *testing.T) {
	var path, secret string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, secret = r.URL.Path, r.Header.Get("X-Livento-Internal-Secret")
		_, _ = w.Write([]byte(`{"success":true,"data":{"enabled":true,"code":" A01 ","accepting":true,"seq":12}}`))
	}))
	defer server.Close()
	state, err := NewAIRuntimeOverlayClient(server.URL, "media-secret", time.Second).ResolveOverlay(context.Background(), "t-1", "s-1")
	if err != nil || !state.Enabled || state.Code != "A01" || state.Seq != 12 {
		t.Fatalf("state = %+v, err = %v", state, err)
	}
	if path != "/internal/v1/ai-runtime/sessions/t-1/s-1/overlay" || secret != "media-secret" {
		t.Fatalf("path = %q, secret sent = %v", path, secret != "")
	}
}

func TestOverlayClientTurnsUpstreamFailureIntoAnError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer server.Close()
	if _, err := NewAIRuntimeOverlayClient(server.URL, "s", time.Second).ResolveOverlay(context.Background(), "t-1", "s-1"); err == nil {
		t.Fatal("a 502 must be an error so the card hides")
	}
	if NewAIRuntimeOverlayClient(server.URL, "", time.Second) != nil {
		t.Fatal("a client without a secret must not be built")
	}
}
