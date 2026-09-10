package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPLiventoAPIDecodesEnvelopeAndDoesNotLeakResponseDataOnError(t *testing.T) {
	const accessToken = "private-access-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+accessToken {
			t.Errorf("authorization header was not set")
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/ai-runtime/ready") {
			_, _ = fmt.Fprint(w, `{"success":true,"data":{"ok":true,"status":"ready"}}`)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"success":false,"data":{"token":"never-print-this-token"},"error":{"code":"DENIED","message":"not allowed"},"request_id":"request-1"}`)
	}))
	defer server.Close()

	api := newHTTPLiventoAPI(server.URL+"/api/v1", accessToken, time.Second)
	if err := api.Health(context.Background()); err != nil {
		t.Fatalf("health: %v", err)
	}
	readiness, err := api.RuntimeReadiness(context.Background(), "tenant-1")
	if err != nil || !readiness.OK {
		t.Fatalf("readiness = %#v, %v", readiness, err)
	}
	_, err = api.ListMedia(context.Background(), "tenant-1")
	if err == nil {
		t.Fatal("expected API error")
	}
	if strings.Contains(err.Error(), "never-print-this-token") || strings.Contains(err.Error(), accessToken) {
		t.Fatalf("error leaked a token: %v", err)
	}
}

func TestPrivateNoStoreCachePolicy(t *testing.T) {
	for _, value := range []string{"private, no-store", "NO-STORE, max-age=0, PRIVATE"} {
		if !hasPrivateNoStore(value) {
			t.Errorf("expected %q to pass", value)
		}
	}
	for _, value := range []string{"", "private", "no-store", "public, no-store"} {
		if hasPrivateNoStore(value) {
			t.Errorf("expected %q to fail", value)
		}
	}
}

func TestStartRuntimeRequiresPrivateNoStoreResponse(t *testing.T) {
	for _, test := range []struct {
		name         string
		cacheControl string
		wantError    bool
	}{
		{name: "protected response", cacheControl: "private, no-store"},
		{name: "missing cache protection", wantError: true},
		{name: "public response", cacheControl: "public, no-store", wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if test.cacheControl != "" {
					w.Header().Set("Cache-Control", test.cacheControl)
				}
				_, _ = fmt.Fprint(w, `{"success":true,"data":{"session":null,"media_sources":[],"replayed":false}}`)
			}))
			defer server.Close()

			api := newHTTPLiventoAPI(server.URL+"/api/v1", "access-token", time.Second)
			_, err := api.StartRuntime(context.Background(), "tenant-1", "session-1", false, "idempotency-1")
			if test.wantError && (err == nil || !strings.Contains(err.Error(), "private, no-store")) {
				t.Fatalf("error = %v, want cache protection error", err)
			}
			if !test.wantError && err != nil {
				t.Fatalf("StartRuntime: %v", err)
			}
		})
	}
}
