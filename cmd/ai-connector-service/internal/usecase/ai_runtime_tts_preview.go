package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	ttsPreviewMaxRunes   = 300
	ttsPreviewMaxWAV     = 4 << 20
	ttsPreviewTimeout    = 40 * time.Second
	ttsPreviewPerMinute  = 6
	ttsPreviewCacheTTL   = 10 * time.Minute
	ttsPreviewCacheMax   = 32
	ttsPreviewVoiceIDMax = 512
)

// PreviewTTSVoice asks the Runtime for a WAV of one voice. Runtime statuses map to the domain errors; nothing from the
// upstream body or URL is logged or returned.
func (c *HTTPAIRuntimeClient) PreviewTTSVoice(ctx context.Context, voiceID, text string) ([]byte, error) {
	if c == nil || c.baseURL == "" || c.internalToken == "" || c.apiKey == "" {
		return nil, domain.ErrTTSPreviewUnavailable
	}
	payload, err := json.Marshal(map[string]string{"voice_id": voiceID, "text": text})
	if err != nil {
		return nil, domain.ErrTTSPreviewInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, ttsPreviewTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/tts/preview", bytes.NewReader(payload))
	if err != nil {
		return nil, domain.ErrTTSPreviewUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "audio/wav")
	req.Header.Set("User-Agent", "livento-ai-connector/1.0")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("X-Livento-Internal-Token", c.internalToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.logger.Warn("ai runtime tts preview unavailable", "class", "transport")
		return nil, domain.ErrTTSPreviewUnavailable
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusBadRequest:
		return nil, domain.ErrTTSPreviewUnknown
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, domain.ErrTTSPreviewBusy
	case resp.StatusCode != http.StatusOK:
		c.logger.Warn("ai runtime tts preview unavailable", "class", "status", "status", resp.StatusCode)
		return nil, domain.ErrTTSPreviewUnavailable
	}
	wav, err := io.ReadAll(io.LimitReader(resp.Body, ttsPreviewMaxWAV+1))
	if err != nil || len(wav) == 0 || len(wav) > ttsPreviewMaxWAV || !bytes.HasPrefix(wav, []byte("RIFF")) {
		c.logger.Warn("ai runtime tts preview unavailable", "class", "malformed")
		return nil, domain.ErrTTSPreviewUnavailable
	}
	return wav, nil
}

type ttsPreviewEntry struct {
	wav     []byte
	expires time.Time
}

type ttsVoicePreviewUsecase struct {
	source domain.TTSVoicePreviewSource
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]ttsPreviewEntry
	hits  map[string][]time.Time
}

// NewTTSVoicePreviewUsecase wraps the Runtime preview with validation, a per-workspace limit (6 renders a minute;
// cached plays are free) and a small cache keyed by voice and text.
func NewTTSVoicePreviewUsecase(source domain.TTSVoicePreviewSource) domain.TTSVoicePreviewUsecase {
	return &ttsVoicePreviewUsecase{
		source: source, now: time.Now,
		cache: map[string]ttsPreviewEntry{}, hits: map[string][]time.Time{},
	}
}

func validPreviewText(text string) bool {
	if text == "" || utf8.RuneCountInString(text) > ttsPreviewMaxRunes {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (u *ttsVoicePreviewUsecase) Preview(ctx context.Context, tenantID, voiceID, text string) ([]byte, error) {
	tenantID, voiceID, text = strings.TrimSpace(tenantID), strings.TrimSpace(voiceID), strings.TrimSpace(text)
	if u == nil || u.source == nil {
		return nil, domain.ErrTTSPreviewUnavailable
	}
	if tenantID == "" || voiceID == "" || len(voiceID) > ttsPreviewVoiceIDMax || !validPreviewText(text) {
		return nil, domain.ErrTTSPreviewInvalid
	}
	key := voiceID + "\x00" + text
	now := u.now()
	u.mu.Lock()
	if e, ok := u.cache[key]; ok && now.Before(e.expires) {
		u.mu.Unlock()
		return e.wav, nil
	}
	recent := u.hits[tenantID][:0:0]
	for _, t := range u.hits[tenantID] {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	if len(recent) >= ttsPreviewPerMinute {
		u.hits[tenantID] = recent
		u.mu.Unlock()
		return nil, domain.ErrTTSPreviewRateLimited
	}
	u.hits[tenantID] = append(recent, now)
	u.mu.Unlock()

	wav, err := u.source.PreviewTTSVoice(ctx, voiceID, text)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	if len(u.cache) >= ttsPreviewCacheMax {
		for k, e := range u.cache { // drop expired first, then any one entry: the cache is only a play-again shortcut
			if !now.Before(e.expires) {
				delete(u.cache, k)
			}
		}
		for k := range u.cache {
			if len(u.cache) < ttsPreviewCacheMax {
				break
			}
			delete(u.cache, k)
		}
	}
	u.cache[key] = ttsPreviewEntry{wav: wav, expires: now.Add(ttsPreviewCacheTTL)}
	u.mu.Unlock()
	return wav, nil
}
