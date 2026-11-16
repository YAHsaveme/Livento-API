package httpdelivery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/config"
)

type overlayUsecase struct {
	domain.LiveKitRuntimeUsecase
	out *domain.StudioOverlay
	err error
}

func (o overlayUsecase) GetStudioOverlay(context.Context, string) (*domain.StudioOverlay, error) {
	return o.out, o.err
}

func serveOverlay(uc domain.LiveKitRuntimeUsecase) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	NewLiveKitRuntimeHandler(uc, config.JWTConfig{}).RegisterPublicRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/studio-layout/some-token/overlay", nil))
	return rec
}

func TestOverlayEndpointServesTheBareContractNoStore(t *testing.T) {
	code := "A01"
	rec := serveOverlay(overlayUsecase{out: &domain.StudioOverlay{V: 1, Code: &code, Seq: 12}})
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || strings.TrimSpace(rec.Body.String()) != `{"v":1,"code":"A01","seq":12}` {
		t.Fatalf("%d cache=%q body=%s", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}
	rec = serveOverlay(overlayUsecase{out: &domain.StudioOverlay{V: 1, Seq: 13}})
	if strings.TrimSpace(rec.Body.String()) != `{"v":1,"code":null,"seq":13}` {
		t.Fatalf("hidden body = %s", rec.Body.String())
	}
}

func TestOverlayEndpointAnswers404WithoutSayingWhy(t *testing.T) {
	rec := serveOverlay(overlayUsecase{err: domain.ErrStudioLayoutTokenInvalid})
	if rec.Code != 404 || strings.Contains(strings.ToLower(rec.Body.String()), "expired") || strings.Contains(strings.ToLower(rec.Body.String()), "scope") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}
