package usecase

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAIRuntimeTTSVoiceClientUsesTypedTenantScopedContract(t *testing.T) {
	referenceWAV := []byte("RIFF-test-reference")
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != "Bearer tts-voice-key" {
			t.Errorf("missing provider bearer credential")
		}
		switch r.Method {
		case http.MethodPost:
			if r.URL.Path != "/v1/voices" || r.Header.Get("X-Tenant-Id") != "tenant-a" {
				t.Errorf("create route path=%q tenant=%q", r.URL.Path, r.Header.Get("X-Tenant-Id"))
			}
			if r.URL.Query().Get("display_name") != "Giọng Livento" || r.URL.Query().Get("style") != "natural" || r.URL.Query().Get("preset") != "false" {
				t.Errorf("unexpected create query: %s", r.URL.RawQuery)
			}
			if r.Header.Get("X-Request-ID") != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
				t.Errorf("deterministic request identity missing: %q", r.Header.Get("X-Request-ID"))
			}
			body := make([]byte, len(referenceWAV))
			_, _ = r.Body.Read(body)
			if !bytes.Equal(body, referenceWAV) || r.Header.Get("Content-Type") != "audio/wav" {
				t.Errorf("unexpected reference WAV: %q content-type=%q", body, r.Header.Get("Content-Type"))
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"object":"voice_profile","voice_profile_id":"provider/profile-1","profile_kind":"cloned","display_name":"Giọng Livento"}`))
		case http.MethodGet:
			if r.URL.EscapedPath() != "/v1/voices/provider%2Fprofile-1" || r.Header.Get("X-Tenant-Id") != "tenant-a" {
				t.Errorf("get route escaped_path=%q tenant=%q", r.URL.EscapedPath(), r.Header.Get("X-Tenant-Id"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"voice_profile","voice_profile_id":"provider/profile-1","tenant_id":"tenant-a","profile_kind":"cloned","display_name":"Giọng Livento","provider_name":"vieneu","provider_model_revision":"v3","created_at":"2026-08-24T00:00:00Z"}`))
		case http.MethodDelete:
			if r.URL.EscapedPath() != "/v1/voices/provider%2Fprofile-1" || r.Header.Get("X-Tenant-Id") != "tenant-b" {
				t.Errorf("delete route escaped_path=%q tenant=%q", r.URL.EscapedPath(), r.Header.Get("X-Tenant-Id"))
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	client, err := NewAIRuntimeTTSVoiceClient(AIRuntimeTTSVoiceClientOptions{
		BaseURL:    server.URL + "/v1",
		APIKey:     "tts-voice-key",
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("NewAIRuntimeTTSVoiceClient() error = %v", err)
	}
	profile, err := client.CreateProfile(context.Background(), "tenant-a", TTSVoiceProviderCreateRequest{
		DisplayName:     "Giọng Livento",
		Style:           "natural",
		ReferenceWAV:    referenceWAV,
		RequestIdentity: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if err != nil {
		t.Fatalf("CreateProfile() error = %v", err)
	}
	if profile.ID != "provider/profile-1" || profile.ProfileKind != "cloned" {
		t.Fatalf("unexpected provider profile: %#v", profile)
	}
	verified, err := client.GetProfile(context.Background(), "tenant-a", profile.ID)
	if err != nil || verified.TenantID != "tenant-a" || verified.DisplayName != "Giọng Livento" {
		t.Fatalf("GetProfile() profile=%#v error=%v", verified, err)
	}
	if err := client.DeleteProfile(context.Background(), "tenant-b", profile.ID); err != nil {
		t.Fatalf("DeleteProfile() error = %v", err)
	}
	if requests != 3 {
		t.Fatalf("provider requests=%d, want 3", requests)
	}
}

func TestAIRuntimeTTSVoiceClientDoesNotRetainProviderErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"detail":"provider-secret-payload"}`))
	}))
	defer server.Close()
	client, err := NewAIRuntimeTTSVoiceClient(AIRuntimeTTSVoiceClientOptions{
		BaseURL:    server.URL + "/v1",
		APIKey:     "tts-voice-key",
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	_, err = client.CreateProfile(context.Background(), "tenant-a", TTSVoiceProviderCreateRequest{DisplayName: "test", Preset: true})
	if err == nil || bytes.Contains([]byte(err.Error()), []byte("provider-secret-payload")) {
		t.Fatalf("provider error leaked body: %v", err)
	}
}
