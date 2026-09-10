package usecase

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	liveAvatarPCMRate        = 24000
	liveAvatarPCMChannels    = 1
	liveAvatarPCMBitDepth    = 16
	defaultLiveAvatarMaxPCM  = 16 << 20
	maxAIRuntimeTTSTextRunes = 4000
)

type LiveAvatarSynthesisRequest struct {
	TenantID               string
	StreamSessionID        string
	ProviderVoiceProfileID string
	Text                   string
}

type LiveAvatarSpeechPipeline interface {
	GenerateReply(ctx context.Context, message string) (string, error)
	Synthesize(ctx context.Context, req LiveAvatarSynthesisRequest) ([]byte, error)
	LLMConfigured() bool
	TTSConfigured() bool
}

type LiveAvatarPipelineOptions struct {
	LLMBaseURL        string
	LLMAPIKey         string
	LLMModel          string
	SystemPrompt      string
	TTSProvider       string
	TTSBaseURL        string
	TTSAPIKey         string
	TTSModel          string
	ElevenLabsBaseURL string
	ElevenLabsAPIKey  string
	ElevenLabsVoiceID string
	ElevenLabsModelID string
	ElevenLabsSpeed   float64
	HTTPClient        *http.Client
	Timeout           time.Duration
	MaxPCMBytes       int64
}

type OpenAICompatibleLiveAvatarPipeline struct {
	llmBaseURL        *url.URL
	llmAPIKey         string
	llmModel          string
	systemPrompt      string
	ttsBaseURL        *url.URL
	ttsAPIKey         string
	ttsModel          string
	ttsProvider       string
	elevenLabsBaseURL *url.URL
	elevenLabsAPIKey  string
	elevenLabsVoiceID string
	elevenLabsModelID string
	elevenLabsSpeed   float64
	httpClient        HTTPServiceDoer
	maxPCMBytes       int64
}

func NewOpenAICompatibleLiveAvatarPipeline(
	opts LiveAvatarPipelineOptions,
) (*OpenAICompatibleLiveAvatarPipeline, error) {
	llmURL, err := parseOptionalPipelineURL(opts.LLMBaseURL, "LIVEAVATAR_LLM_BASE_URL")
	if err != nil {
		return nil, err
	}
	ttsProvider := strings.ToLower(strings.TrimSpace(opts.TTSProvider))
	if ttsProvider == "" {
		if strings.TrimSpace(opts.ElevenLabsBaseURL) != "" ||
			strings.TrimSpace(opts.ElevenLabsAPIKey) != "" ||
			strings.TrimSpace(opts.ElevenLabsVoiceID) != "" {
			ttsProvider = "elevenlabs"
		} else {
			ttsProvider = "openai-compatible"
		}
	}
	if ttsProvider != "openai-compatible" && ttsProvider != "ai-runtime-v1" && ttsProvider != "elevenlabs" {
		return nil, fmt.Errorf("%w: LIVEAVATAR_TTS_PROVIDER must be openai-compatible, ai-runtime-v1, or elevenlabs", domain.ErrLiveAvatarNotConfigured)
	}
	ttsURL, err := parseOptionalPipelineURL(opts.TTSBaseURL, "LIVEAVATAR_TTS_BASE_URL")
	if err != nil {
		return nil, err
	}
	elevenLabsURL, err := parseOptionalPipelineURL(opts.ElevenLabsBaseURL, "LIVEAVATAR_ELEVENLABS_BASE_URL")
	if err != nil {
		return nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		timeout := opts.Timeout
		if timeout <= 0 {
			timeout = 45 * time.Second
		}
		client = newLiveAvatarOutboundHTTPClient(timeout)
	}
	maxPCM := opts.MaxPCMBytes
	if maxPCM <= 0 {
		maxPCM = defaultLiveAvatarMaxPCM
	}
	elevenLabsSpeed := opts.ElevenLabsSpeed
	if elevenLabsSpeed < 0.7 || elevenLabsSpeed > 1.2 {
		elevenLabsSpeed = 1.15
	}
	return &OpenAICompatibleLiveAvatarPipeline{
		llmBaseURL:        llmURL,
		llmAPIKey:         strings.TrimSpace(opts.LLMAPIKey),
		llmModel:          strings.TrimSpace(opts.LLMModel),
		systemPrompt:      strings.TrimSpace(opts.SystemPrompt),
		ttsBaseURL:        ttsURL,
		ttsAPIKey:         strings.TrimSpace(opts.TTSAPIKey),
		ttsModel:          strings.TrimSpace(opts.TTSModel),
		ttsProvider:       ttsProvider,
		elevenLabsBaseURL: elevenLabsURL,
		elevenLabsAPIKey:  strings.TrimSpace(opts.ElevenLabsAPIKey),
		elevenLabsVoiceID: strings.TrimSpace(opts.ElevenLabsVoiceID),
		elevenLabsModelID: strings.TrimSpace(opts.ElevenLabsModelID),
		elevenLabsSpeed:   elevenLabsSpeed,
		httpClient:        client,
		maxPCMBytes:       maxPCM,
	}, nil
}

func (p *OpenAICompatibleLiveAvatarPipeline) LLMConfigured() bool {
	return p != nil && p.llmBaseURL != nil && p.llmAPIKey != "" && p.llmModel != ""
}

func (p *OpenAICompatibleLiveAvatarPipeline) TTSConfigured() bool {
	if p == nil {
		return false
	}
	if p.ttsProvider == "elevenlabs" {
		return p.elevenLabsBaseURL != nil && p.elevenLabsAPIKey != "" &&
			p.elevenLabsVoiceID != "" && p.elevenLabsModelID != ""
	}
	if p.ttsProvider == "ai-runtime-v1" {
		return p.ttsBaseURL != nil && p.ttsAPIKey != ""
	}
	return p.ttsBaseURL != nil && p.ttsAPIKey != "" && p.ttsModel != ""
}

func (p *OpenAICompatibleLiveAvatarPipeline) GenerateReply(ctx context.Context, message string) (string, error) {
	if !p.LLMConfigured() {
		return "", fmt.Errorf("%w: custom LLM is incomplete", domain.ErrLiveAvatarNotConfigured)
	}
	messages := make([]map[string]string, 0, 2)
	if p.systemPrompt != "" {
		messages = append(messages, map[string]string{"role": "system", "content": p.systemPrompt})
	}
	messages = append(messages, map[string]string{"role": "user", "content": strings.TrimSpace(message)})
	var response struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	err := p.doPipelineJSON(ctx, p.llmBaseURL, "/chat/completions", p.llmAPIKey, map[string]any{
		"model":    p.llmModel,
		"messages": messages,
		"stream":   false,
	}, &response)
	if err != nil {
		return "", err
	}
	if len(response.Choices) == 0 || strings.TrimSpace(response.Choices[0].Message.Content) == "" {
		return "", errors.New("custom LLM returned no assistant reply")
	}
	return strings.TrimSpace(response.Choices[0].Message.Content), nil
}

func (p *OpenAICompatibleLiveAvatarPipeline) Synthesize(
	ctx context.Context,
	req LiveAvatarSynthesisRequest,
) ([]byte, error) {
	if !p.TTSConfigured() {
		return nil, fmt.Errorf("%w: custom TTS is incomplete", domain.ErrLiveAvatarNotConfigured)
	}
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" {
		return nil, fmt.Errorf("%w: speech text is required", domain.ErrValidation)
	}
	if req.ProviderVoiceProfileID != "" && p.ttsProvider != "ai-runtime-v1" {
		return nil, fmt.Errorf("%w: selected voice profiles require ai-runtime-v1", domain.ErrLiveAvatarNotConfigured)
	}
	if p.ttsProvider == "elevenlabs" {
		return p.synthesizeElevenLabs(ctx, req.Text)
	}
	if p.ttsProvider == "ai-runtime-v1" {
		return p.synthesizeAIRuntimeV1(ctx, req)
	}
	target := joinServiceURL(p.ttsBaseURL, "/audio/speech")
	payload, err := json.Marshal(map[string]any{
		"model":           p.ttsModel,
		"input":           req.Text,
		"response_format": "pcm",
	})
	if err != nil {
		return nil, fmt.Errorf("encode custom TTS request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create custom TTS request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+p.ttsAPIKey)
	request.Header.Set("Accept", "application/octet-stream, audio/wav")
	request.Header.Set("Content-Type", "application/json")
	response, err := p.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("call custom TTS: %w", err)
	}
	defer response.Body.Close()
	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	body, err := io.ReadAll(io.LimitReader(response.Body, p.maxPCMBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read custom TTS response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, newPipelineHTTPError("custom TTS", response.StatusCode, body)
	}
	if int64(len(body)) > p.maxPCMBytes {
		return nil, errors.New("custom TTS response exceeds configured audio limit")
	}
	if strings.Contains(contentType, "mpeg") || strings.Contains(contentType, "mp3") ||
		(len(body) >= 3 && string(body[:3]) == "ID3") {
		return nil, domain.ErrLiveAvatarAudioFormat
	}
	return normalizeLiveAvatarPCM(body)
}

func (p *OpenAICompatibleLiveAvatarPipeline) synthesizeAIRuntimeV1(
	ctx context.Context,
	req LiveAvatarSynthesisRequest,
) ([]byte, error) {
	req.TenantID = strings.TrimSpace(req.TenantID)
	req.StreamSessionID = strings.TrimSpace(req.StreamSessionID)
	req.ProviderVoiceProfileID = strings.TrimSpace(req.ProviderVoiceProfileID)
	if req.TenantID == "" || req.StreamSessionID == "" || len(req.StreamSessionID) > 128 {
		return nil, fmt.Errorf("%w: tenant and a valid stream session are required for AI Runtime TTS", domain.ErrValidation)
	}
	if utf8.RuneCountInString(req.Text) > maxAIRuntimeTTSTextRunes {
		return nil, fmt.Errorf("%w: AI Runtime TTS text exceeds %d characters", domain.ErrValidation, maxAIRuntimeTTSTextRunes)
	}
	if len(req.ProviderVoiceProfileID) > 256 {
		return nil, fmt.Errorf("%w: voice profile id exceeds 256 characters", domain.ErrValidation)
	}
	target := joinServiceURL(p.ttsBaseURL, "/speech")
	payload := map[string]any{
		"text":            req.Text,
		"language":        "vi",
		"speed":           1.0,
		"response_format": "pcm",
		"sample_rate":     liveAvatarPCMRate,
		"session_id":      req.StreamSessionID,
	}
	if req.ProviderVoiceProfileID != "" {
		payload["voice_profile_id"] = req.ProviderVoiceProfileID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode AI Runtime TTS request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create AI Runtime TTS request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+p.ttsAPIKey)
	request.Header.Set("X-Tenant-Id", req.TenantID)
	request.Header.Set("Accept", "application/octet-stream, audio/pcm, audio/wav")
	request.Header.Set("Content-Type", "application/json")
	response, err := p.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("call AI Runtime TTS: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, p.maxPCMBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read AI Runtime TTS response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, newPipelineHTTPError("AI Runtime TTS", response.StatusCode, responseBody)
	}
	if int64(len(responseBody)) > p.maxPCMBytes {
		return nil, errors.New("AI Runtime TTS response exceeds configured audio limit")
	}
	return normalizeLiveAvatarPCM(responseBody)
}

func (p *OpenAICompatibleLiveAvatarPipeline) synthesizeElevenLabs(ctx context.Context, text string) ([]byte, error) {
	target := joinServiceURL(
		p.elevenLabsBaseURL,
		"/v1/text-to-speech/"+url.PathEscape(p.elevenLabsVoiceID),
	)
	query := target.Query()
	query.Set("output_format", "pcm_24000")
	target.RawQuery = query.Encode()
	payload, err := json.Marshal(map[string]any{
		"text":          strings.TrimSpace(text),
		"model_id":      p.elevenLabsModelID,
		"language_code": "vi",
		"voice_settings": map[string]any{
			"speed":             p.elevenLabsSpeed,
			"stability":         0.68,
			"similarity_boost":  0.8,
			"style":             0.12,
			"use_speaker_boost": true,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("encode ElevenLabs TTS request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create ElevenLabs TTS request: %w", err)
	}
	request.Header.Set("xi-api-key", p.elevenLabsAPIKey)
	request.Header.Set("Accept", "application/octet-stream")
	request.Header.Set("Content-Type", "application/json")
	response, err := p.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("call ElevenLabs TTS: %w", err)
	}
	defer response.Body.Close()
	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	body, err := io.ReadAll(io.LimitReader(response.Body, p.maxPCMBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read ElevenLabs TTS response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, newPipelineHTTPError("ElevenLabs TTS", response.StatusCode, body)
	}
	if int64(len(body)) > p.maxPCMBytes {
		return nil, errors.New("ElevenLabs TTS response exceeds configured audio limit")
	}
	if strings.Contains(contentType, "mpeg") || strings.Contains(contentType, "mp3") ||
		(len(body) >= 3 && string(body[:3]) == "ID3") {
		return nil, domain.ErrLiveAvatarAudioFormat
	}
	return normalizeLiveAvatarPCM(body)
}

func (p *OpenAICompatibleLiveAvatarPipeline) doPipelineJSON(
	ctx context.Context,
	base *url.URL,
	path, apiKey string,
	body any,
	dst any,
) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode pipeline request: %w", err)
	}
	target := joinServiceURL(base, path)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("create pipeline request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+apiKey)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := p.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("call custom LLM: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read custom LLM response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return newPipelineHTTPError("custom LLM", response.StatusCode, responseBody)
	}
	if err := json.Unmarshal(responseBody, dst); err != nil {
		return errors.New("decode custom LLM response")
	}
	return nil
}

func parseOptionalPipelineURL(raw, name string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("%w: %s must be an absolute URL", domain.ErrLiveAvatarNotConfigured, name)
	}
	if parsed.Scheme != "https" && !isLoopbackHost(parsed.Hostname()) {
		return nil, fmt.Errorf("%w: %s requires HTTPS outside localhost", domain.ErrLiveAvatarNotConfigured, name)
	}
	return parsed, nil
}

func newPipelineHTTPError(service string, status int, _ []byte) error {
	// Provider error bodies are intentionally not retained. Some compatible
	// gateways echo request details, and persisting that text could leak a
	// prompt or credential into session metadata/logs.
	return fmt.Errorf("%s returned HTTP %d", service, status)
}

func normalizeLiveAvatarPCM(body []byte) ([]byte, error) {
	if len(body) == 0 {
		return nil, domain.ErrLiveAvatarAudioFormat
	}
	if bytes.HasPrefix(body, []byte("RIFF")) {
		return extractLiveAvatarWAVPCM(body)
	}
	if len(body)%2 != 0 {
		return nil, domain.ErrLiveAvatarAudioFormat
	}
	return body, nil
}

func extractLiveAvatarWAVPCM(wav []byte) ([]byte, error) {
	if len(wav) < 44 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		return nil, domain.ErrLiveAvatarAudioFormat
	}
	var (
		formatOK bool
		pcm      []byte
	)
	for offset := 12; offset+8 <= len(wav); {
		chunkID := string(wav[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(wav[offset+4 : offset+8]))
		start := offset + 8
		end := start + size
		if size < 0 || end > len(wav) {
			return nil, domain.ErrLiveAvatarAudioFormat
		}
		switch chunkID {
		case "fmt ":
			if size < 16 {
				return nil, domain.ErrLiveAvatarAudioFormat
			}
			audioFormat := binary.LittleEndian.Uint16(wav[start : start+2])
			channels := binary.LittleEndian.Uint16(wav[start+2 : start+4])
			rate := binary.LittleEndian.Uint32(wav[start+4 : start+8])
			bits := binary.LittleEndian.Uint16(wav[start+14 : start+16])
			formatOK = audioFormat == 1 &&
				channels == liveAvatarPCMChannels &&
				rate == liveAvatarPCMRate &&
				bits == liveAvatarPCMBitDepth
		case "data":
			pcm = wav[start:end]
		}
		offset = end
		if offset%2 != 0 {
			offset++
		}
	}
	if !formatOK || len(pcm) == 0 || len(pcm)%2 != 0 {
		return nil, domain.ErrLiveAvatarAudioFormat
	}
	return pcm, nil
}
