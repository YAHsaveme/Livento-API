package httpdelivery

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type fakeMediaHealth struct {
	view *domain.MediaHealthView
	err  error
	got  [3]string
}

func (f *fakeMediaHealth) MediaHealth(_ context.Context, tenantID, sessionID, generation string) (*domain.MediaHealthView, error) {
	f.got = [3]string{tenantID, sessionID, generation}
	return f.view, f.err
}

func mediaHealthGet(h *InternalAIRuntimeHandler, secret, query string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	h.RegisterRoutes(r)
	req := httptest.NewRequest(http.MethodGet, "/sessions/t1/s1/media-health"+query, nil)
	if secret != "" {
		req.Header.Set("X-Livento-Internal-Secret", secret)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestMediaHealthRouteIsInertWithoutTheSupervisorAndAuthenticated(t *testing.T) {
	off := NewInternalAIRuntimeHandler(nil, "s3cret", nil)
	if rec := mediaHealthGet(off, "s3cret", "?generation=g"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "MEDIA_JOIN_DISABLED") {
		t.Fatalf("no source wired: %d %s", rec.Code, rec.Body.String())
	}
	src := &fakeMediaHealth{view: &domain.MediaHealthView{Generation: "g", State: "published", Unusable: []domain.MediaInterval{}}}
	on := NewInternalAIRuntimeHandler(nil, "s3cret", nil)
	on.SetMediaHealth(src)
	for _, secret := range []string{"", "wrong"} {
		if rec := mediaHealthGet(on, secret, "?generation=g"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("secret %q: %d", secret, rec.Code)
		}
	}
	if src.got != [3]string{} {
		t.Fatal("an unauthenticated call must not read")
	}
	if rec := mediaHealthGet(on, "s3cret", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("generation is required: %d", rec.Code)
	}
	rec := mediaHealthGet(on, "s3cret", "?generation=g")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || src.got != [3]string{"t1", "s1", "g"} || !strings.Contains(rec.Body.String(), `"state":"published"`) {
		t.Fatalf("ok: %d %s %v", rec.Code, rec.Body.String(), src.got)
	}
	src.err = domain.ErrMediaSessionNotFound
	if rec := mediaHealthGet(on, "s3cret", "?generation=g"); rec.Code != http.StatusNotFound {
		t.Fatalf("not found: %d", rec.Code)
	}
	src.err = errors.New("db down")
	if rec := mediaHealthGet(on, "s3cret", "?generation=g"); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "db down") {
		t.Fatalf("a read failure must not leak its text: %d %s", rec.Code, rec.Body.String())
	}
}
