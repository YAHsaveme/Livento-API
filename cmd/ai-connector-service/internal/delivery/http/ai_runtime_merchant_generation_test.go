package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
)

type generationManagerStub struct {
	usecase.MerchantPreparationManager
	tenant, session string
	err             error
}

func (s *generationManagerStub) StartGeneration(_ context.Context, t, se string) (map[string]any, error) {
	s.tenant, s.session = t, se
	return map[string]any{"status": "running", "total": 2, "batch_id": "b1"}, s.err
}

func (s *generationManagerStub) GetGeneration(_ context.Context, t, se string) (map[string]any, error) {
	s.tenant, s.session = t, se
	return map[string]any{"status": "idle", "total": 2, "done": 0, "products": []any{}}, s.err
}

func (s *generationManagerStub) CancelGeneration(_ context.Context, t, se string) (map[string]any, error) {
	s.tenant, s.session = t, se
	return map[string]any{"status": "idle"}, s.err
}

func callGeneration(t *testing.T, stub *generationManagerStub, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	handler := NewAIRuntimeHandler(nil, nil)
	handler.SetMerchantPreparation(stub)
	router := chi.NewRouter()
	router.Route("/tenants/{tenantID}/sessions/{sessionID}", func(r chi.Router) {
		r.Post("/merchant-preparation/generate", handler.GenerateMerchantPreparation)
		r.Get("/merchant-preparation/generation", handler.GetMerchantGeneration)
		r.Post("/merchant-preparation/generation/cancel", handler.CancelMerchantGeneration)
	})
	req := httptest.NewRequest(method, "/tenants/t1/sessions/s1"+path, strings.NewReader(""))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "user-1"))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestMerchantGenerationHandlers(t *testing.T) {
	stub := &generationManagerStub{}
	if rec := callGeneration(t, stub, http.MethodPost, "/merchant-preparation/generate"); rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"batch_id":"b1"`) || stub.tenant != "t1" || stub.session != "s1" {
		t.Fatalf("generate = %d %s", rec.Code, rec.Body.String())
	}
	if rec := callGeneration(t, stub, http.MethodGet, "/merchant-preparation/generation"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"idle"`) {
		t.Fatalf("get = %d %s", rec.Code, rec.Body.String())
	}
	if rec := callGeneration(t, stub, http.MethodPost, "/merchant-preparation/generation/cancel"); rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body.String())
	}
	stub.err = domain.ErrAIRuntimeInvalidTransition
	if rec := callGeneration(t, stub, http.MethodPost, "/merchant-preparation/generation/cancel"); rec.Code != http.StatusConflict {
		t.Fatalf("conflict = %d", rec.Code)
	}
}

func TestMerchantGenerationErrorsDoNotLeakRuntimeDetail(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{&usecase.AIRuntimeHTTPError{StatusCode: 422, Detail: "secret pydantic detail"}, http.StatusBadRequest},
		{&usecase.AIRuntimeHTTPError{StatusCode: 404, Detail: "secret pydantic detail"}, http.StatusNotFound},
		{&usecase.AIRuntimeHTTPError{StatusCode: 409, Detail: "secret pydantic detail"}, http.StatusConflict},
		{&usecase.AIRuntimeHTTPError{StatusCode: 500, Detail: "secret pydantic detail"}, http.StatusInternalServerError},
		{&usecase.AIRuntimeHTTPError{StatusCode: 401, Detail: "secret pydantic detail"}, http.StatusBadGateway},
		{errors.New("dial tcp 10.0.0.5: refused"), http.StatusBadGateway},
	}
	for _, c := range cases {
		rec := callGeneration(t, &generationManagerStub{err: c.err}, http.MethodPost, "/merchant-preparation/generate")
		if rec.Code != c.want || strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "10.0.0.5") {
			t.Fatalf("%v -> %d %s", c.err, rec.Code, rec.Body.String())
		}
	}
}
