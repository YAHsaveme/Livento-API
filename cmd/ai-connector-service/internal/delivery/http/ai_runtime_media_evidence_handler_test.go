package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/executioncontract"
)

// mediaControlDouble is a DOUBLE of the control usecase's evidence methods.
type mediaControlDouble struct {
	domain.AIRuntimeControlUsecase
	got    usecase.MediaEvidenceInput
	tenant string
	err    error
}

func (m *mediaControlDouble) GetMediaExecution(context.Context, string, string) (usecase.MediaExecution, error) {
	return usecase.MediaExecution{State: executioncontract.State{Phase: executioncontract.Ready}}, m.err
}

func (m *mediaControlDouble) SubmitMediaEvidence(_ context.Context, tenant, _ string, in usecase.MediaEvidenceInput) (usecase.MediaEvidenceResult, error) {
	m.got, m.tenant = in, tenant
	return usecase.MediaEvidenceResult{Status: "applied"}, m.err
}

func mediaRouter(control domain.AIRuntimeControlUsecase, mediaSecret string) http.Handler {
	r := chi.NewRouter()
	r.Route("/internal/v1/ai-runtime", NewAIRuntimeOperatorHandler(nil, control, "operator", mediaSecret).RegisterRoutes)
	return r
}

func TestMediaEvidenceRoutesRequireTheInternalSecret(t *testing.T) {
	control := &mediaControlDouble{}
	for name, secret := range map[string]string{"missing": "", "wrong": "nope"} {
		router := mediaRouter(control, "media-secret")
		req := httptest.NewRequest(http.MethodPost, "/internal/v1/ai-runtime/sessions/t1/s1/execution/evidence", bytes.NewReader([]byte(`{}`)))
		if secret != "" {
			req.Header.Set("X-Livento-Internal-Secret", secret)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || control.tenant != "" {
			t.Fatalf("%s: status=%d tenant=%q", name, rec.Code, control.tenant)
		}
	}
	// The operator secret does not open the media routes.
	req := httptest.NewRequest(http.MethodGet, "/internal/v1/ai-runtime/sessions/t1/s1/execution", nil)
	req.Header.Set("X-Livento-Internal-Secret", "operator")
	rec := httptest.NewRecorder()
	mediaRouter(control, "media-secret").ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("operator secret status = %d", rec.Code)
	}
}

func TestMediaEvidenceRoutesRelayAndMapRejections(t *testing.T) {
	control := &mediaControlDouble{}
	router := mediaRouter(control, "media-secret")
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
		req.Header.Set("X-Livento-Internal-Secret", "media-secret")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	rec := do(http.MethodPost, "/internal/v1/ai-runtime/sessions/t1/s1/execution/evidence", `{"kind":"runtime_ready","expected_generation":"g","readiness_id":"mr:1","destination_id":"d","source_id":"s","egress_id":"EG"}`)
	if rec.Code != http.StatusOK || control.tenant != "t1" || control.got.ExpectedGeneration != "g" || control.got.Kind != executioncontract.RuntimeReady {
		t.Fatalf("status=%d got=%+v", rec.Code, control.got)
	}
	if rec := do(http.MethodGet, "/internal/v1/ai-runtime/sessions/t1/s1/execution", ""); rec.Code != http.StatusOK {
		t.Fatalf("get status = %d", rec.Code)
	}
	control.err = &usecase.MediaEvidenceError{Code: "uncorrelated_media"}
	rec = do(http.MethodPost, "/internal/v1/ai-runtime/sessions/t1/s1/execution/evidence", `{"kind":"first_ai_broadcast"}`)
	var envelope struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &envelope)
	if rec.Code != http.StatusConflict || envelope.Error.Code != "uncorrelated_media" {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := do(http.MethodPost, "/internal/v1/ai-runtime/sessions/t1/s1/execution/evidence", `not json`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json status = %d", rec.Code)
	}
}
