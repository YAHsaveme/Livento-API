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
	"github.com/livento/livento/pkg/middleware"
)

type ttsPreviewStub struct {
	wav []byte
	err error
	got [3]string
}

func (s *ttsPreviewStub) Preview(_ context.Context, tenantID, voiceID, text string) ([]byte, error) {
	s.got = [3]string{tenantID, voiceID, text}
	return s.wav, s.err
}

func postTTSPreview(h *AIRuntimeHandler, userID, body string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/ai-runtime", func(r chi.Router) { h.RegisterRoutes(r) })
	ctx := context.Background()
	if userID != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, userID)
	}
	req := httptest.NewRequest(http.MethodPost, "/workspaces/tenant-1/ai-runtime/tts-voices/preview", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

const previewBody = `{"voice_id":"v1","text":"Xin chào."}`

func TestTTSPreviewRequiresAuthenticatedUser(t *testing.T) {
	h := NewAIRuntimeHandler(nil, nil)
	h.SetTTSPreview(&ttsPreviewStub{wav: []byte("RIFF")})
	if rec := postTTSPreview(h, "", previewBody); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestTTSPreviewWithoutAUsecaseIs503(t *testing.T) {
	h := NewAIRuntimeHandler(nil, nil)
	if rec := postTTSPreview(h, "user-1", previewBody); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestTTSPreviewReturnsTheAudioForThisWorkspace(t *testing.T) {
	stub := &ttsPreviewStub{wav: []byte("RIFFdata")}
	h := NewAIRuntimeHandler(nil, nil)
	h.SetTTSPreview(stub)
	rec := postTTSPreview(h, "user-1", previewBody)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/wav" || rec.Body.String() != "RIFFdata" {
		t.Fatalf("status=%d type=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if stub.got != [3]string{"tenant-1", "v1", "Xin chào."} {
		t.Fatalf("usecase got %v", stub.got)
	}
}

func TestTTSPreviewMapsUsecaseErrors(t *testing.T) {
	for want, errs := range map[int][]error{
		http.StatusBadRequest:         {domain.ErrTTSPreviewInvalid, domain.ErrTTSPreviewUnknown},
		http.StatusTooManyRequests:    {domain.ErrTTSPreviewRateLimited, domain.ErrTTSPreviewBusy},
		http.StatusServiceUnavailable: {domain.ErrTTSPreviewUnavailable, errors.New("anything else")},
	} {
		for _, err := range errs {
			h := NewAIRuntimeHandler(nil, nil)
			h.SetTTSPreview(&ttsPreviewStub{err: err})
			if rec := postTTSPreview(h, "user-1", previewBody); rec.Code != want {
				t.Errorf("%v: status=%d, want %d", err, rec.Code, want)
			}
		}
	}
}

func TestTTSPreviewRejectsABadBodyWithoutCallingTheUsecase(t *testing.T) {
	stub := &ttsPreviewStub{wav: []byte("RIFF")}
	h := NewAIRuntimeHandler(nil, nil)
	h.SetTTSPreview(stub)
	if rec := postTTSPreview(h, "user-1", "not json"); rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", rec.Code)
	}
	if stub.got != [3]string{} {
		t.Fatalf("usecase must not run, got %v", stub.got)
	}
}

func TestTTSPreviewErrorBodyDoesNotEchoTheText(t *testing.T) {
	h := NewAIRuntimeHandler(nil, nil)
	h.SetTTSPreview(&ttsPreviewStub{err: domain.ErrTTSPreviewUnavailable})
	rec := postTTSPreview(h, "user-1", `{"voice_id":"v1","text":"BÍ-MẬT-12345"}`)
	if strings.Contains(rec.Body.String(), "BÍ-MẬT-12345") {
		t.Fatalf("the text leaked into the error body: %s", rec.Body.String())
	}
}
