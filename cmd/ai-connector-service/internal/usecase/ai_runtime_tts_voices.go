package usecase

import (
	"context"
	"encoding/json"
	"io"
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
	// ttsVoicesFetchTimeout bounds the shared upstream fetch independently of any caller.
	ttsVoicesFetchTimeout = 8 * time.Second
)

// ListTTSVoices asks the Runtime for its voices. Both credentials are required; any Runtime-side failure or contract
// violation degrades to (nil, false, nil) and the picker just hides. Only the caller's own cancellation is returned as
// an error, so it is never mistaken for a Runtime outage. Logs carry a fixed class or status, never the raw error.
func (c *HTTPAIRuntimeClient) ListTTSVoices(ctx context.Context) ([]domain.TTSVoice, bool, error) {
	if c == nil || c.baseURL == "" || c.internalToken == "" || c.apiKey == "" {
		return nil, false, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/tts/voices", nil)
	if err != nil {
		return nil, false, nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "livento-ai-connector/1.0")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("X-Livento-Internal-Token", c.internalToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		c.logger.Warn("ai runtime tts voices unavailable", "class", "transport")
		return nil, false, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		c.logger.Warn("ai runtime tts voices unavailable", "class", "status", "status", resp.StatusCode)
		return nil, false, nil
	}
	var body struct {
		Voices    *[]domain.TTSVoice `json:"voices"`
		Available bool               `json:"available"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		c.logger.Warn("ai runtime tts voices unavailable", "class", "malformed")
		return nil, false, nil
	}
	if body.Voices == nil {
		c.logger.Warn("ai runtime tts voices unavailable", "class", "malformed")
		return nil, false, nil
	}
	if !body.Available {
		return nil, false, nil
	}
	return sanitizeTTSVoices(*body.Voices), true, nil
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

type ttsVoiceFlight struct {
	done      chan struct{}
	voices    []domain.TTSVoice
	available bool
}

type ttsVoiceUsecase struct {
	source  domain.TTSVoiceSource
	now     func() time.Time
	timeout time.Duration

	mu        sync.Mutex
	voices    []domain.TTSVoice
	available bool
	expires   time.Time
	flight    *ttsVoiceFlight
}

// NewTTSVoiceUsecase caches the Runtime voice list globally (voices are not tenant data): 60 s on success, 10 s on
// failure. A nil source is always unavailable. The upstream fetch runs outside the lock under a service-owned timeout
// and is shared by every concurrent miss; a waiter whose ctx is done returns unavailable without touching the cache.
func NewTTSVoiceUsecase(source domain.TTSVoiceSource) domain.TTSVoiceUsecase {
	return &ttsVoiceUsecase{source: source, now: time.Now, timeout: ttsVoicesFetchTimeout}
}

func (u *ttsVoiceUsecase) List(ctx context.Context) ([]domain.TTSVoice, bool) {
	if u == nil || u.source == nil {
		return nil, false
	}
	u.mu.Lock()
	if u.now().Before(u.expires) {
		voices, available := u.voices, u.available
		u.mu.Unlock()
		return voices, available
	}
	f := u.flight
	if f == nil {
		f = &ttsVoiceFlight{done: make(chan struct{})}
		u.flight = f
		go u.fetch(f)
	}
	u.mu.Unlock()
	select {
	case <-f.done:
		return f.voices, f.available
	case <-ctx.Done():
		return nil, false
	}
}

// fetch runs under the service-owned timeout, so an error here is a Runtime outage (or our own deadline), never a
// caller's cancellation; both are cached negative.
func (u *ttsVoiceUsecase) fetch(f *ttsVoiceFlight) {
	ctx, cancel := context.WithTimeout(context.Background(), u.timeout)
	defer cancel()
	voices, available, err := u.source.ListTTSVoices(ctx)
	if err != nil || !available {
		voices, available = nil, false
	}
	ttl := ttsVoicesTTL
	if !available {
		ttl = ttsVoicesNegateTTL
	}
	u.mu.Lock()
	f.voices, f.available = voices, available
	u.voices, u.available, u.expires = voices, available, u.now().Add(ttl)
	u.flight = nil
	u.mu.Unlock()
	close(f.done)
}
