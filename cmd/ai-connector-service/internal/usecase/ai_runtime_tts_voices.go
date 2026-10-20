package usecase

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	ttsVoicesMax       = 200
	ttsVoiceFieldMax   = 128
	ttsVoicesTTL       = 60 * time.Second
	ttsVoicesNegateTTL = 10 * time.Second
)

// ListTTSVoices asks the Runtime for its voices. Any failure degrades to (nil, false, nil): the picker just hides.
func (c *HTTPAIRuntimeClient) ListTTSVoices(ctx context.Context) ([]domain.TTSVoice, bool, error) {
	if c == nil || c.internalToken == "" {
		return nil, false, nil
	}
	var resp struct {
		Voices    []domain.TTSVoice `json:"voices"`
		Available bool              `json:"available"`
	}
	headers := http.Header{"X-Livento-Internal-Token": []string{c.internalToken}}
	if err := c.doJSONWithHeaders(ctx, http.MethodGet, "/api/v1/tts/voices", nil, &resp, runtimeAuthViewer, "", "", headers); err != nil {
		c.logger.Warn("ai runtime tts voices unavailable", "error", err)
		return nil, false, nil
	}
	if !resp.Available {
		return nil, false, nil
	}
	return sanitizeTTSVoices(resp.Voices), true, nil
}

// sanitizeTTSVoices trims every field, drops entries without id/name or with oversized fields, dedupes by id and caps the list.
func sanitizeTTSVoices(in []domain.TTSVoice) []domain.TTSVoice {
	out := make([]domain.TTSVoice, 0, len(in))
	seen := map[string]bool{}
	for _, v := range in {
		v.ID, v.Name = strings.TrimSpace(v.ID), strings.TrimSpace(v.Name)
		v.Language, v.Gender = strings.TrimSpace(v.Language), strings.TrimSpace(v.Gender)
		if v.ID == "" || v.Name == "" || seen[v.ID] ||
			len(v.ID) > ttsVoiceFieldMax || len(v.Name) > ttsVoiceFieldMax ||
			len(v.Language) > ttsVoiceFieldMax || len(v.Gender) > ttsVoiceFieldMax {
			continue
		}
		seen[v.ID] = true
		out = append(out, v)
		if len(out) == ttsVoicesMax {
			break
		}
	}
	return out
}

type ttsVoiceUsecase struct {
	source domain.TTSVoiceSource
	now    func() time.Time

	mu        sync.Mutex
	voices    []domain.TTSVoice
	available bool
	expires   time.Time
}

// NewTTSVoiceUsecase caches the Runtime's voice list globally (voices are not tenant data): 60 s on success, 10 s on
// failure. A nil source is always unavailable. ponytail: the lock is held across the fetch so concurrent misses
// coalesce into one request; fine at picker traffic.
func NewTTSVoiceUsecase(source domain.TTSVoiceSource) domain.TTSVoiceUsecase {
	return &ttsVoiceUsecase{source: source, now: time.Now}
}

func (u *ttsVoiceUsecase) List(ctx context.Context) ([]domain.TTSVoice, bool) {
	if u == nil || u.source == nil {
		return nil, false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.now().Before(u.expires) {
		return u.voices, u.available
	}
	voices, available, err := u.source.ListTTSVoices(ctx)
	if err != nil {
		voices, available = nil, false
	}
	ttl := ttsVoicesTTL
	if !available {
		ttl = ttsVoicesNegateTTL
	}
	u.voices, u.available, u.expires = voices, available, u.now().Add(ttl)
	return u.voices, u.available
}
