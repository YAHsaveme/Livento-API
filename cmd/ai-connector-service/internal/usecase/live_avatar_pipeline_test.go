package usecase

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

func TestElevenLabsLiveAvatarPipelineRequestsPCM24000(t *testing.T) {
	t.Parallel()
	pcm := []byte{0, 0, 1, 0, 255, 255}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/text-to-speech/KVzG2JMdZJKi6y7cwERP" {
			t.Errorf("unexpected ElevenLabs path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("output_format") != "pcm_24000" {
			t.Errorf("missing pcm_24000 output format")
		}
		if r.Header.Get("xi-api-key") != "elevenlabs-test-key" {
			t.Errorf("missing ElevenLabs API credential")
		}
		var payload struct {
			Text          string `json:"text"`
			ModelID       string `json:"model_id"`
			LanguageCode  string `json:"language_code"`
			VoiceSettings struct {
				Speed           float64 `json:"speed"`
				Stability       float64 `json:"stability"`
				SimilarityBoost float64 `json:"similarity_boost"`
				Style           float64 `json:"style"`
				UseSpeakerBoost bool    `json:"use_speaker_boost"`
			} `json:"voice_settings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode ElevenLabs payload: %v", err)
		}
		if payload.Text != "Xin chào từ KOL AI" || payload.ModelID != "eleven_flash_v2_5" || payload.LanguageCode != "vi" {
			t.Errorf("unexpected ElevenLabs payload: %+v", payload)
		}
		if payload.VoiceSettings.Speed != 1.15 || payload.VoiceSettings.Stability != 0.68 ||
			payload.VoiceSettings.SimilarityBoost != 0.8 || payload.VoiceSettings.Style != 0.12 ||
			!payload.VoiceSettings.UseSpeakerBoost {
			t.Errorf("unexpected ElevenLabs voice settings: %+v", payload.VoiceSettings)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(pcm)
	}))
	defer server.Close()

	pipeline, err := NewOpenAICompatibleLiveAvatarPipeline(LiveAvatarPipelineOptions{
		TTSProvider:       "elevenlabs",
		ElevenLabsBaseURL: server.URL,
		ElevenLabsAPIKey:  "elevenlabs-test-key",
		ElevenLabsVoiceID: "KVzG2JMdZJKi6y7cwERP",
		ElevenLabsModelID: "eleven_flash_v2_5",
		ElevenLabsSpeed:   1.15,
		HTTPClient:        server.Client(),
	})
	if err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	audio, err := pipeline.Synthesize(context.Background(), LiveAvatarSynthesisRequest{Text: "Xin chào từ KOL AI"})
	if err != nil {
		t.Fatalf("synthesize: %v", err)
	}
	if !bytes.Equal(audio, pcm) {
		t.Fatalf("PCM output changed: %v", audio)
	}
}

func TestLiveAvatarPipelineDoesNotRetainProviderErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"credential-should-not-be-retained"}}`))
	}))
	defer server.Close()

	pipeline, err := NewOpenAICompatibleLiveAvatarPipeline(LiveAvatarPipelineOptions{
		LLMBaseURL: server.URL,
		LLMAPIKey:  "test-key",
		LLMModel:   "test-model",
	})
	if err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	_, err = pipeline.GenerateReply(context.Background(), "hello")
	if err == nil {
		t.Fatal("GenerateReply() error = nil, want provider rejection")
	}
	if strings.Contains(err.Error(), "credential-should-not-be-retained") {
		t.Fatalf("provider error body leaked into error: %v", err)
	}
}

func TestOpenAICompatibleLiveAvatarPipelineUsesBaseV1AndPCM(t *testing.T) {
	t.Parallel()
	pcm := []byte{0, 0, 1, 0, 255, 255}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			if r.Header.Get("Authorization") != "Bearer llm-test-key" {
				t.Errorf("missing LLM bearer credential")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"Xin chào từ KOL AI"}}]}`))
		case "/v1/audio/speech":
			if r.Header.Get("Authorization") != "Bearer tts-test-key" {
				t.Errorf("missing TTS bearer credential")
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(pcm)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	pipeline, err := NewOpenAICompatibleLiveAvatarPipeline(LiveAvatarPipelineOptions{
		LLMBaseURL: server.URL + "/v1",
		LLMAPIKey:  "llm-test-key",
		LLMModel:   "test-llm",
		TTSBaseURL: server.URL + "/v1",
		TTSAPIKey:  "tts-test-key",
		TTSModel:   "test-voice",
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	reply, err := pipeline.GenerateReply(context.Background(), "xin chào")
	if err != nil {
		t.Fatalf("generate reply: %v", err)
	}
	if reply != "Xin chào từ KOL AI" {
		t.Fatalf("unexpected reply: %q", reply)
	}
	audio, err := pipeline.Synthesize(context.Background(), LiveAvatarSynthesisRequest{Text: reply})
	if err != nil {
		t.Fatalf("synthesize: %v", err)
	}
	if !bytes.Equal(audio, pcm) {
		t.Fatalf("PCM output changed: %v", audio)
	}
}

func TestAIRuntimeV1LiveAvatarPipelineUsesCurrentSpeechContract(t *testing.T) {
	t.Parallel()
	pcm := []byte{0, 0, 1, 0, 255, 255}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/speech" {
			t.Errorf("path = %s, want /v1/speech", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer ai-tts-test-key" {
			t.Errorf("missing AI Runtime TTS credential")
		}
		if r.Header.Get("X-Tenant-Id") != "tenant-1" {
			t.Errorf("X-Tenant-Id = %q, want tenant-1", r.Header.Get("X-Tenant-Id"))
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode AI Runtime TTS payload: %v", err)
		}
		if payload["text"] != "Xin chào từ Livento" || payload["response_format"] != "pcm" ||
			payload["voice_profile_id"] != "voice-1" || payload["session_id"] != "stream-session-1" {
			t.Errorf("unexpected AI Runtime TTS payload: %#v", payload)
		}
		if _, exists := payload["input"]; exists {
			t.Errorf("legacy OpenAI input field must not be sent: %#v", payload)
		}
		if _, exists := payload["model"]; exists {
			t.Errorf("legacy OpenAI model field must not be sent: %#v", payload)
		}
		w.Header().Set("Content-Type", "audio/pcm")
		_, _ = w.Write(pcm)
	}))
	defer server.Close()

	pipeline, err := NewOpenAICompatibleLiveAvatarPipeline(LiveAvatarPipelineOptions{
		TTSProvider: "ai-runtime-v1",
		TTSBaseURL:  server.URL + "/v1",
		TTSAPIKey:   "ai-tts-test-key",
		HTTPClient:  server.Client(),
	})
	if err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	if !pipeline.TTSConfigured() {
		t.Fatal("TTSConfigured() = false, want true")
	}
	audio, err := pipeline.Synthesize(context.Background(), LiveAvatarSynthesisRequest{
		TenantID:               "tenant-1",
		StreamSessionID:        "stream-session-1",
		ProviderVoiceProfileID: "voice-1",
		Text:                   "Xin chào từ Livento",
	})
	if err != nil {
		t.Fatalf("synthesize: %v", err)
	}
	if !bytes.Equal(audio, pcm) {
		t.Fatalf("PCM output changed: %v", audio)
	}
}

func TestAIRuntimeV1LiveAvatarPipelineRequiresPerRequestTenantBoundary(t *testing.T) {
	pipeline, err := NewOpenAICompatibleLiveAvatarPipeline(LiveAvatarPipelineOptions{
		TTSProvider: "ai-runtime-v1",
		TTSBaseURL:  "http://localhost:8002/v1",
		TTSAPIKey:   "test-key",
	})
	if err != nil {
		t.Fatalf("create pipeline: %v", err)
	}
	if !pipeline.TTSConfigured() {
		t.Fatal("TTSConfigured() = false, want provider configuration independent of a tenant")
	}
	_, err = pipeline.Synthesize(context.Background(), LiveAvatarSynthesisRequest{
		StreamSessionID: "stream-session-1",
		Text:            "Xin chào",
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Synthesize() error = %v, want tenant validation", err)
	}
}

func TestNormalizeLiveAvatarPCMStripsValidWAVHeader(t *testing.T) {
	t.Parallel()
	pcm := []byte{0, 0, 1, 0, 2, 0}
	wav := buildTestWAV(pcm, 24000, 1, 16)
	got, err := normalizeLiveAvatarPCM(wav)
	if err != nil {
		t.Fatalf("normalize WAV: %v", err)
	}
	if !bytes.Equal(got, pcm) {
		t.Fatalf("unexpected PCM: %v", got)
	}
}

func TestNormalizeLiveAvatarPCMRejectsWrongFormatAndMP3(t *testing.T) {
	t.Parallel()
	if _, err := normalizeLiveAvatarPCM(buildTestWAV([]byte{0, 0}, 16000, 1, 16)); !errors.Is(err, domain.ErrLiveAvatarAudioFormat) {
		t.Fatalf("expected 16 kHz WAV rejection, got %v", err)
	}
	if _, err := normalizeLiveAvatarPCM([]byte{1, 2, 3}); !errors.Is(err, domain.ErrLiveAvatarAudioFormat) {
		t.Fatalf("expected odd raw PCM rejection, got %v", err)
	}
}

func buildTestWAV(pcm []byte, rate uint32, channels, bits uint16) []byte {
	result := make([]byte, 44+len(pcm))
	copy(result[0:4], "RIFF")
	binary.LittleEndian.PutUint32(result[4:8], uint32(len(result)-8))
	copy(result[8:12], "WAVE")
	copy(result[12:16], "fmt ")
	binary.LittleEndian.PutUint32(result[16:20], 16)
	binary.LittleEndian.PutUint16(result[20:22], 1)
	binary.LittleEndian.PutUint16(result[22:24], channels)
	binary.LittleEndian.PutUint32(result[24:28], rate)
	bytesPerSample := uint32(bits / 8)
	binary.LittleEndian.PutUint32(result[28:32], rate*uint32(channels)*bytesPerSample)
	binary.LittleEndian.PutUint16(result[32:34], channels*(bits/8))
	binary.LittleEndian.PutUint16(result[34:36], bits)
	copy(result[36:40], "data")
	binary.LittleEndian.PutUint32(result[40:44], uint32(len(pcm)))
	copy(result[44:], pcm)
	return result
}
