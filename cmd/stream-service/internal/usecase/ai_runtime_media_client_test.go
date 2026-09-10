package usecase

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAIRuntimeMediaSourceClientUsesInternalContractAndValidatesSources(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/ai-runtime/sessions/tenant-1/stream-1/media-sources" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		if r.Header.Get("X-Livento-Internal-Secret") != "internal-secret" {
			t.Fatal("internal secret header missing")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"sources":[{"ai_host_id":"host-1","role":"primary","position":0,"primary":true,"livekit_url":"wss://livekit.test","token":"primary-token"},{"ai_host_id":"host-2","role":"cohost","position":1,"primary":false,"livekit_url":"wss://livekit.test","token":"cohost-token"}]}}`))
	}))
	defer server.Close()

	client := NewAIRuntimeMediaSourceClient(server.URL, "internal-secret", time.Second)
	if client == nil {
		t.Fatal("NewAIRuntimeMediaSourceClient() = nil")
	}
	sources, err := client.ResolveMediaSources(context.Background(), "tenant-1", "stream-1")
	if err != nil {
		t.Fatalf("ResolveMediaSources() error = %v", err)
	}
	if len(sources) != 2 || !sources[0].Primary || sources[1].AIHostID != "host-2" {
		t.Fatalf("sources = %#v", sources)
	}
}
