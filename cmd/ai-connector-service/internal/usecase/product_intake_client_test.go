package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func intakeRuntime(t *testing.T, handler http.HandlerFunc, token string) *HTTPAIRuntimeClient {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: srv.URL, ViewerKey: "viewer-token", InternalToken: token})
}

func TestExtractClientPostsTheTextWithTheInternalToken(t *testing.T) {
	var gotPath, gotToken, gotText string
	client := intakeRuntime(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotToken = r.URL.Path, r.Header.Get("X-Livento-Internal-Token")
		var in struct {
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		gotText = in.Text
		_, _ = w.Write([]byte(`{"facts":[{"type":"feature","text":"Vải cotton","evidence":"vải cotton","flags":["unknown_proper_name"]}],"dropped_count":1,"dropped":[{"reason":"evidence_missing","count":1}]}`))
	}, "internal-secret")
	out, err := client.ExtractProductIntake(context.Background(), "Áo cotton")
	if err != nil || gotPath != "/internal/v1/product-intake/extract" || gotToken != "internal-secret" || gotText != "Áo cotton" {
		t.Fatalf("path=%q token=%q text=%q err=%v", gotPath, gotToken, gotText, err)
	}
	if len(out.Facts) != 1 || out.Facts[0].Flags[0] != "unknown_proper_name" || out.DroppedCount != 1 || out.Dropped[0].Reason != "evidence_missing" {
		t.Fatalf("answer not parsed: %+v", out)
	}
}

func TestExtractClientWithoutInternalTokenIsUnavailableAndSendsNothing(t *testing.T) {
	called := false
	client := intakeRuntime(t, func(http.ResponseWriter, *http.Request) { called = true }, "")
	_, err := client.ExtractProductIntake(context.Background(), "Áo cotton")
	var ie *ProductIntakeError
	if !errors.As(err, &ie) || ie.Code != "INTAKE_UNAVAILABLE" || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}

func TestExtractClientTreatsAnyRuntime413AsTooLargeThroughTheService(t *testing.T) {
	client := intakeRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		_, _ = w.Write([]byte(`Request Entity Too Large`)) // not JSON: the Runtime's global body limit answers in its own shape
	}, "internal-secret")
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
	svc.extractor = client
	_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	if status, code := intakeCode(t, err); status != 413 || code != "INTAKE_TOO_LARGE" {
		t.Fatalf("got %d %s", status, code)
	}
}

func TestExtractClientIsAnExtractorTheServiceCanUse(t *testing.T) {
	var _ ProductIntakeExtractor = (*HTTPAIRuntimeClient)(nil)
}
