package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPRelayAPISeparatesManagementAndCapabilityCredentials(t *testing.T) {
	const managementToken = "management-token"
	const relayToken = "lcr_relay-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/healthz":
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/comment-relay/grants") && r.Method == http.MethodPost:
			if r.Header.Get("Authorization") != "Bearer "+managementToken {
				t.Errorf("management authorization = %q", r.Header.Get("Authorization"))
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Pragma", "no-cache")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"grant": map[string]any{"id": validSessionID, "expires_at": time.Now().Add(time.Hour)},
				"token": relayToken, "ingest_path": "/api/v1/comment-relay/messages",
			}})
		case r.URL.Path == "/api/v1/comment-relay/messages":
			if r.Header.Get("Authorization") != "Bearer "+relayToken {
				t.Errorf("relay authorization = %q", r.Header.Get("Authorization"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"duplicate": false}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	api := newHTTPRelayAPI(server.URL+"/api/v1", managementToken, time.Second)
	created, err := api.CreateGrant(context.Background(), "tenant-1", validSessionID)
	if err != nil {
		t.Fatalf("CreateGrant() error = %v", err)
	}
	if _, err := api.Ingest(context.Background(), created.Token, syntheticRelayMessage("run", 1, "desktop_companion", time.Now())); err != nil {
		t.Fatalf("Ingest() error = %v", err)
	}
}
