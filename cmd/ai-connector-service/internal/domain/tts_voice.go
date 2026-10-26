package domain

import (
	"context"
	"errors"
)

// TTSVoice is one voice the Runtime's TTS can speak with; Language and Gender are empty when the engine does not say.
type TTSVoice struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Language string `json:"language,omitempty"`
	Gender   string `json:"gender,omitempty"`
}

// TTSVoiceSource lists the Runtime's voices; available=false means the TTS is down or not configured (never an error).
type TTSVoiceSource interface {
	ListTTSVoices(ctx context.Context) (voices []TTSVoice, available bool, err error)
}

// TTSVoiceUsecase is the cached, tenant-independent voice list behind the merchant picker.
type TTSVoiceUsecase interface {
	List(ctx context.Context) (voices []TTSVoice, available bool)
}

var (
	ErrTTSPreviewInvalid     = errors.New("tts preview: invalid text or voice")
	ErrTTSPreviewUnknown     = errors.New("tts preview: voice is not offered")
	ErrTTSPreviewBusy        = errors.New("tts preview: another preview is running")
	ErrTTSPreviewRateLimited = errors.New("tts preview: rate limited")
	ErrTTSPreviewUnavailable = errors.New("tts preview: unavailable")
)

// TTSVoicePreviewSource asks the Runtime for a short WAV of one offered voice.
type TTSVoicePreviewSource interface {
	PreviewTTSVoice(ctx context.Context, voiceID, text string) (wav []byte, err error)
}

// TTSVoicePreviewUsecase lets a workspace member hear an offered voice: bounded text, per-workspace rate limit and a
// short cache so repeated plays do not reach the shared TTS server.
type TTSVoicePreviewUsecase interface {
	Preview(ctx context.Context, tenantID, voiceID, text string) (wav []byte, err error)
}
