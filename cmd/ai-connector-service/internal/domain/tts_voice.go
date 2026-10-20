package domain

import "context"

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
