package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func intakeRuntime(t *testing.T, handler http.HandlerFunc, token string) *HTTPAIRuntimeClient {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: srv.URL, ViewerKey: "viewer-token", InternalToken: token})
}

func TestExtractClientPostsTheTextWithTheInternalToken(t *testing.T) {
	var gotPath, gotToken, gotText string
	var gotBody map[string]any
	client := intakeRuntime(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotToken = r.URL.Path, r.Header.Get("X-Livento-Internal-Token")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		gotText, _ = gotBody["text"].(string)
		_, _ = w.Write([]byte(`{"facts":[{"type":"feature","text":"Vải cotton","evidence":"vải cotton","flags":["unknown_proper_name"]}],"dropped_count":1,"dropped":[{"reason":"evidence_missing","count":1}]}`))
	}, "internal-secret")
	price := int64(199000)
	out, err := client.ExtractProductIntake(context.Background(), "Áo cotton", domain.IntakeProduct{Name: " Áo thun Livento ", PriceVND: &price})
	if err != nil || gotPath != "/internal/v1/product-intake/extract" || gotToken != "internal-secret" || gotText != "Áo cotton" {
		t.Fatalf("path=%q token matched=%t text=%q err=%v", gotPath, gotToken == "internal-secret", gotText, err)
	}
	if gotBody["product_name"] != "Áo thun Livento" || gotBody["price_vnd"] != float64(199000) {
		t.Fatalf("product context not sent: %v", gotBody)
	}
	if len(out.Facts) != 1 || out.Facts[0].Flags[0] != "unknown_proper_name" || out.DroppedCount != 1 || out.Dropped[0].Reason != "evidence_missing" {
		t.Fatalf("answer not parsed: %+v", out)
	}
}

func TestExtractClientCapsProductNameAndSendsZeroPrice(t *testing.T) {
	var gotBody map[string]any
	client := intakeRuntime(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{"facts":[]}`))
	}, "internal-secret")
	price := int64(0)
	if _, err := client.ExtractProductIntake(context.Background(), "Áo cotton", domain.IntakeProduct{
		Name: strings.Repeat("Á", 501), PriceVND: &price,
	}); err != nil {
		t.Fatal(err)
	}
	if gotBody["product_name"] != strings.Repeat("Á", 500) || gotBody["price_vnd"] != float64(0) {
		t.Fatalf("capped name or zero price missing from request")
	}
}

func TestExtractClientOmitsAnUnknownProductContext(t *testing.T) {
	var gotBody map[string]any
	client := intakeRuntime(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{"facts":[]}`))
	}, "internal-secret")
	if _, err := client.ExtractProductIntake(context.Background(), "Áo cotton", domain.IntakeProduct{Name: "  "}); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotBody["product_name"]; ok {
		t.Fatalf("blank name sent: %v", gotBody)
	}
	if _, ok := gotBody["price_vnd"]; ok {
		t.Fatalf("unknown price sent: %v", gotBody)
	}
}

func TestExtractClientWithoutInternalTokenIsUnavailableAndSendsNothing(t *testing.T) {
	called := false
	client := intakeRuntime(t, func(http.ResponseWriter, *http.Request) { called = true }, "")
	_, err := client.ExtractProductIntake(context.Background(), "Áo cotton", domain.IntakeProduct{})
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
