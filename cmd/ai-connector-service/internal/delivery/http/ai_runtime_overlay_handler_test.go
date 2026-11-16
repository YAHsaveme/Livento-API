package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

type overlayStub struct{ tenant, session string }

func (o *overlayStub) Get(_ context.Context, tenant, session string) usecase.OverlayView {
	o.tenant, o.session = tenant, session
	code := "A01"
	return usecase.OverlayView{Enabled: true, Code: &code, Accepting: true, Seq: 12}
}

func overlayRequest(h *AIRuntimeOperatorHandler, secret string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	h.RegisterRoutes(r)
	req := httptest.NewRequest(http.MethodGet, "/sessions/t-1/s-1/overlay", nil)
	if secret != "" {
		req.Header.Set("X-Livento-Internal-Secret", secret)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestOverlayRouteNeedsTheMediaSecret(t *testing.T) {
	stub := &overlayStub{}
	h := NewAIRuntimeOperatorHandler(nil, nil, "operator-secret", "media-secret")
	h.SetOverlay(stub)
	for name, secret := range map[string]string{"none": "", "wrong": "x", "operator": "operator-secret"} {
		if rec := overlayRequest(h, secret); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s secret: %d want 401", name, rec.Code)
		}
	}
	if stub.session != "" {
		t.Fatal("overlay read reached without a valid secret")
	}
}

func TestOverlayRouteServesTheViewNoStore(t *testing.T) {
	stub := &overlayStub{}
	h := NewAIRuntimeOperatorHandler(nil, nil, "operator-secret", "media-secret")
	h.SetOverlay(stub)
	rec := overlayRequest(h, "media-secret")
	if rec.Code != 200 || stub.tenant != "t-1" || stub.session != "s-1" || rec.Header().Get("Cache-Control") != "private, no-store" ||
		!strings.Contains(rec.Body.String(), `"code":"A01"`) || !strings.Contains(rec.Body.String(), `"seq":12`) {
		t.Fatalf("%d %s cache=%q", rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"))
	}
}

func TestOverlayRouteWithoutServiceIsDisabledNotAnError(t *testing.T) {
	rec := overlayRequest(NewAIRuntimeOperatorHandler(nil, nil, "operator-secret", "media-secret"), "media-secret")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"enabled":false`) || !strings.Contains(rec.Body.String(), `"code":null`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}
