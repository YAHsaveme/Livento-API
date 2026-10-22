package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
)

type ttsVoicesStub struct {
	voices    []domain.TTSVoice
	available bool
}

func (s ttsVoicesStub) List(context.Context) ([]domain.TTSVoice, bool) { return s.voices, s.available }

func getTTSVoices(h *AIRuntimeHandler, userID string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/ai-runtime", func(r chi.Router) { h.RegisterRoutes(r) })
	ctx := context.Background()
	if userID != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, userID)
	}
	req := httptest.NewRequest(http.MethodGet, "/workspaces/tenant-1/ai-runtime/tts-voices", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

type ttsVoicesPayload struct {
	Data struct {
		Voices    []map[string]string `json:"voices"`
		Available bool                `json:"available"`
	} `json:"data"`
}

func TestTTSVoicesRequiresAuthenticatedUser(t *testing.T) {
	h := NewAIRuntimeHandler(nil, nil)
	h.SetTTSVoices(ttsVoicesStub{available: true})
	if rec := getTTSVoices(h, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestTTSVoicesShape(t *testing.T) {
	h := NewAIRuntimeHandler(nil, nil)
	h.SetTTSVoices(ttsVoicesStub{available: true, voices: []domain.TTSVoice{
		{ID: "a", Name: "Hai Dang", Language: "vi", Gender: "male"},
		{ID: "b", Name: "Mai"},
	}})
	rec := getTTSVoices(h, "user-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var p ttsVoicesPayload
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if !p.Data.Available || len(p.Data.Voices) != 2 || p.Data.Voices[0]["language"] != "vi" || p.Data.Voices[0]["gender"] != "male" {
		t.Fatalf("body=%s", rec.Body.String())
	}
	if _, has := p.Data.Voices[1]["language"]; has {
		t.Fatalf("empty language must be omitted: %s", rec.Body.String())
	}
}

func TestTTSVoicesUnavailablePaths(t *testing.T) {
	down := NewAIRuntimeHandler(nil, nil)
	down.SetTTSVoices(ttsVoicesStub{})
	for name, h := range map[string]*AIRuntimeHandler{"not wired": NewAIRuntimeHandler(nil, nil), "tts down": down} {
		t.Run(name, func(t *testing.T) {
			rec := getTTSVoices(h, "user-1")
			var p ttsVoicesPayload
			if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != http.StatusOK {
				t.Fatalf("status=%d err=%v body=%s", rec.Code, err, rec.Body.String())
			}
			if p.Data.Available || p.Data.Voices == nil || len(p.Data.Voices) != 0 {
				t.Fatalf("body=%s", rec.Body.String())
			}
		})
	}
}
