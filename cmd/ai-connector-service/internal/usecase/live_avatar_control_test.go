package usecase

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type memoryLiveAvatarRepo struct {
	session *domain.LiveAvatarSession
}

func (r *memoryLiveAvatarRepo) GetLiveAvatarStreamBinding(context.Context, string, string) (*domain.AIRuntimeStreamBinding, error) {
	return &domain.AIRuntimeStreamBinding{
		TenantID:        "tenant",
		StreamSessionID: "stream",
		AIHostID:        "host",
		AIHostConfigID:  "config",
		StreamStatus:    "ready",
	}, nil
}

func (r *memoryLiveAvatarRepo) ClaimLiveAvatarSession(_ context.Context, session *domain.LiveAvatarSession) (*domain.LiveAvatarSessionClaim, error) {
	copy := *session
	copy.ID = "db-session"
	copy.CreatedAt = time.Now().UTC()
	copy.UpdatedAt = copy.CreatedAt
	r.session = &copy
	return &domain.LiveAvatarSessionClaim{Session: r.session, Acquired: true}, nil
}

func (r *memoryLiveAvatarRepo) CompleteLiveAvatarSessionStart(_ context.Context, _, _ string, completion domain.LiveAvatarSessionStartCompletion) (*domain.LiveAvatarSession, error) {
	r.session.ProviderSessionID = completion.ProviderSessionID
	r.session.Status = domain.LiveAvatarSessionStatusActive
	r.session.ConnectionState = domain.LiveAvatarConnectionConnected
	r.session.StartedAt = &completion.StartedAt
	return r.session, nil
}

func (r *memoryLiveAvatarRepo) MarkLiveAvatarSessionStatus(_ context.Context, _, _, status, connectionState, lastError string, occurredAt time.Time) (*domain.LiveAvatarSession, error) {
	r.session.Status = status
	r.session.ConnectionState = connectionState
	r.session.LastError = lastError
	if status == domain.LiveAvatarSessionStatusStopped || status == domain.LiveAvatarSessionStatusFailed {
		r.session.StoppedAt = &occurredAt
	}
	return r.session, nil
}

func (*memoryLiveAvatarRepo) UpdateLiveAvatarSessionEvent(context.Context, string, string, string, string, time.Time) error {
	return nil
}

func (r *memoryLiveAvatarRepo) GetLiveAvatarSession(context.Context, string, string) (*domain.LiveAvatarSession, error) {
	if r.session == nil {
		return nil, domain.ErrLiveAvatarSessionNotFound
	}
	return r.session, nil
}

type fakeLiveAvatarProvider struct {
	request LiveAvatarProviderSessionRequest
	stopped string
}

func (p *fakeLiveAvatarProvider) CreateSessionToken(_ context.Context, req LiveAvatarProviderSessionRequest) (string, error) {
	p.request = req
	return "short-lived-token", nil
}

func (*fakeLiveAvatarProvider) StartSession(context.Context, string) (LiveAvatarProviderSessionStart, error) {
	return LiveAvatarProviderSessionStart{
		SessionID:          "provider-session",
		LiveKitURL:         "wss://room.livekit.cloud",
		LiveKitClientToken: "viewer-token",
		LiveKitAgentToken:  "agent-token",
		WebSocketURL:       "wss://events.liveavatar.com/session?token=secret",
		MaxDurationSeconds: 60,
	}, nil
}

func (p *fakeLiveAvatarProvider) StopSession(_ context.Context, sessionID, _ string) error {
	p.stopped = sessionID
	return nil
}

type fakeLiveAvatarTransport struct {
	connected bool
	media     domain.LiveAvatarMediaToken
	pcm       []byte
	command   string
}

func (t *fakeLiveAvatarTransport) Connect(_ context.Context, _ LiveAvatarTransportRef, start LiveAvatarTransportStart) error {
	t.connected = true
	t.media = domain.LiveAvatarMediaToken{
		LiveKitURL: start.LiveKitURL,
		Token:      start.LiveKitClientToken,
		ExpiresIn:  start.MaxDurationSeconds,
	}
	return nil
}
func (t *fakeLiveAvatarTransport) Media(string, string) (*domain.LiveAvatarMediaToken, error) {
	if !t.connected {
		return nil, domain.ErrLiveAvatarTransportMissing
	}
	copy := t.media
	return &copy, nil
}
func (t *fakeLiveAvatarTransport) Speak(_ context.Context, _, _ string, pcm []byte) (string, error) {
	t.pcm = append([]byte(nil), pcm...)
	return "speak-event", nil
}
func (t *fakeLiveAvatarTransport) Command(_ context.Context, _, _, eventType string) (string, error) {
	t.command = eventType
	return "command-event", nil
}
func (t *fakeLiveAvatarTransport) Close(string, string) error {
	t.connected = false
	return nil
}
func (t *fakeLiveAvatarTransport) CloseAll() {}

type fakeLiveAvatarPipeline struct{}

func (fakeLiveAvatarPipeline) GenerateReply(context.Context, string) (string, error) {
	return "Câu trả lời an toàn", nil
}
func (fakeLiveAvatarPipeline) Synthesize(context.Context, LiveAvatarSynthesisRequest) ([]byte, error) {
	return []byte{0, 0, 1, 0}, nil
}
func (fakeLiveAvatarPipeline) LLMConfigured() bool { return true }
func (fakeLiveAvatarPipeline) TTSConfigured() bool { return true }

type capturingLiveAvatarPipeline struct {
	request LiveAvatarSynthesisRequest
	calls   int
}

func (*capturingLiveAvatarPipeline) GenerateReply(context.Context, string) (string, error) {
	return "Câu trả lời an toàn", nil
}

func (p *capturingLiveAvatarPipeline) Synthesize(_ context.Context, req LiveAvatarSynthesisRequest) ([]byte, error) {
	p.request = req
	p.calls++
	return []byte{0, 0, 1, 0}, nil
}

func (*capturingLiveAvatarPipeline) LLMConfigured() bool { return true }
func (*capturingLiveAvatarPipeline) TTSConfigured() bool { return true }

type tenantVoiceResolver struct {
	tenantID string
	localID  string
	profile  *domain.TTSVoiceProfile
	calls    []string
}

func (r *tenantVoiceResolver) GetTTSVoiceProfile(_ context.Context, tenantID, profileID string) (*domain.TTSVoiceProfile, error) {
	r.calls = append(r.calls, tenantID+"/"+profileID)
	if tenantID != r.tenantID || profileID != r.localID {
		return nil, domain.ErrTTSVoiceProfileNotFound
	}
	copy := *r.profile
	return &copy, nil
}

func TestLiveAvatarControlStartsTenantBoundSandboxAndReturnsOnlyViewerMedia(t *testing.T) {
	t.Parallel()
	repo := &memoryLiveAvatarRepo{}
	provider := &fakeLiveAvatarProvider{}
	transport := &fakeLiveAvatarTransport{}
	control := NewLiveAvatarControlUsecase(repo, provider, transport, fakeLiveAvatarPipeline{}, LiveAvatarControlOptions{
		Enabled:        true,
		Configured:     true,
		SandboxDefault: true,
	})
	result, err := control.StartSession(
		context.Background(),
		"tenant",
		"stream",
		"owner",
		"idempotency-key",
		domain.StartLiveAvatarSessionRequest{},
	)
	if err != nil {
		t.Fatalf("start LiveAvatar: %v", err)
	}
	if provider.request.AvatarID != domain.LiveAvatarSandboxAvatarID || !provider.request.Sandbox {
		t.Fatalf("unexpected sandbox provider request: %#v", provider.request)
	}
	if result.Session.ProviderAvatarID != domain.LiveAvatarSandboxAvatarID ||
		result.Session.Status != domain.LiveAvatarSessionStatusActive {
		t.Fatalf("unexpected session: %#v", result.Session)
	}
	if result.Media == nil || result.Media.Token != "viewer-token" {
		t.Fatalf("viewer media missing: %#v", result.Media)
	}
	if _, exists := result.Session.Metadata["session_token"]; exists {
		t.Fatal("session credential must not be persisted in metadata")
	}
}

func TestLiveAvatarControlRejectsNonSandboxAvatarInSandbox(t *testing.T) {
	t.Parallel()
	control := NewLiveAvatarControlUsecase(
		&memoryLiveAvatarRepo{},
		&fakeLiveAvatarProvider{},
		&fakeLiveAvatarTransport{},
		fakeLiveAvatarPipeline{},
		LiveAvatarControlOptions{Enabled: true, Configured: true, SandboxDefault: true},
	)
	sandbox := true
	_, err := control.StartSession(
		context.Background(),
		"tenant",
		"stream",
		"owner",
		"idempotency-key",
		domain.StartLiveAvatarSessionRequest{AvatarID: "another-avatar", IsSandbox: &sandbox},
	)
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected validation error, got %v", err)
	}
}

func TestLiveAvatarControlUsesConfiguredProductionAvatar(t *testing.T) {
	t.Parallel()
	repo := &memoryLiveAvatarRepo{}
	provider := &fakeLiveAvatarProvider{}
	control := NewLiveAvatarControlUsecase(
		repo,
		provider,
		&fakeLiveAvatarTransport{},
		fakeLiveAvatarPipeline{},
		LiveAvatarControlOptions{
			Enabled:         true,
			Configured:      true,
			SandboxDefault:  false,
			DefaultAvatarID: "green-paradise-presenter",
		},
	)
	production := false
	result, err := control.StartSession(
		context.Background(),
		"tenant",
		"stream",
		"owner",
		"production-idempotency-key",
		domain.StartLiveAvatarSessionRequest{IsSandbox: &production},
	)
	if err != nil {
		t.Fatalf("start production LiveAvatar: %v", err)
	}
	if provider.request.AvatarID != "green-paradise-presenter" || provider.request.Sandbox {
		t.Fatalf("unexpected production provider request: %#v", provider.request)
	}
	if result.Session.ProviderAvatarID != "green-paradise-presenter" || result.Session.IsSandbox {
		t.Fatalf("unexpected production session: %#v", result.Session)
	}
	health := control.Health(context.Background())
	if !health.OK || !health.ProductionAvatarConfigured || health.SandboxDefault {
		t.Fatalf("unexpected production health: %#v", health)
	}
}

func TestLiveAvatarControlProductionHealthRequiresDefaultAvatar(t *testing.T) {
	t.Parallel()
	control := NewLiveAvatarControlUsecase(
		&memoryLiveAvatarRepo{},
		&fakeLiveAvatarProvider{},
		&fakeLiveAvatarTransport{},
		fakeLiveAvatarPipeline{},
		LiveAvatarControlOptions{Enabled: true, Configured: true, SandboxDefault: false},
	)
	health := control.Health(context.Background())
	if health.OK || health.ProductionAvatarConfigured {
		t.Fatalf("production should not be ready without a default avatar: %#v", health)
	}
}

func TestLiveAvatarControlRoutesVoicePerRequestAndRejectsCrossTenantProfile(t *testing.T) {
	repo := &memoryLiveAvatarRepo{session: &domain.LiveAvatarSession{
		TenantID:        "tenant-a",
		StreamSessionID: "stream-a",
		Status:          domain.LiveAvatarSessionStatusActive,
		ConnectionState: domain.LiveAvatarConnectionConnected,
	}}
	pipeline := &capturingLiveAvatarPipeline{}
	resolver := &tenantVoiceResolver{
		tenantID: "tenant-a",
		localID:  "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		profile: &domain.TTSVoiceProfile{
			ID:                "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
			TenantID:          "tenant-a",
			Provider:          domain.TTSVoiceProviderAIRuntimeV1,
			ProviderProfileID: "provider-secret-a",
			Status:            domain.TTSVoiceProfileStatusActive,
		},
	}
	control := NewLiveAvatarControlUsecase(
		repo,
		&fakeLiveAvatarProvider{},
		&fakeLiveAvatarTransport{connected: true},
		pipeline,
		LiveAvatarControlOptions{
			Enabled:       true,
			Configured:    true,
			VoiceProfiles: resolver,
		},
	)

	_, err := control.Speak(context.Background(), "tenant-a", "stream-a", domain.LiveAvatarSpeakRequest{
		Text:           "Xin chào",
		VoiceProfileID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
	})
	if err != nil {
		t.Fatalf("Speak() error = %v", err)
	}
	if pipeline.calls != 1 || pipeline.request.TenantID != "tenant-a" ||
		pipeline.request.StreamSessionID != "stream-a" ||
		pipeline.request.ProviderVoiceProfileID != "provider-secret-a" {
		t.Fatalf("unexpected per-request synthesis route: calls=%d request=%#v", pipeline.calls, pipeline.request)
	}

	_, err = control.Speak(context.Background(), "tenant-b", "stream-a", domain.LiveAvatarSpeakRequest{
		Text:           "Không được dùng giọng tenant A",
		VoiceProfileID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
	})
	if !errors.Is(err, domain.ErrTTSVoiceProfileNotFound) {
		t.Fatalf("cross-tenant Speak() error = %v, want profile not found", err)
	}
	if pipeline.calls != 1 {
		t.Fatalf("cross-tenant request reached synthesis pipeline; calls=%d", pipeline.calls)
	}
	if got := resolver.calls; len(got) != 2 ||
		got[0] != "tenant-a/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" ||
		got[1] != "tenant-b/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" {
		t.Fatalf("resolver tenant boundaries = %#v", got)
	}
	_, err = control.Speak(context.Background(), "tenant-a", "stream-a", domain.LiveAvatarSpeakRequest{
		Text:           "ID sai",
		VoiceProfileID: "not-a-uuid",
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("invalid profile id error = %v, want validation", err)
	}
	if len(resolver.calls) != 2 || pipeline.calls != 1 {
		t.Fatalf("invalid profile id reached repository or pipeline: resolver=%#v calls=%d", resolver.calls, pipeline.calls)
	}
}

func TestLiveAvatarControlSandboxRendererIsReadyWithoutSpeechPipeline(t *testing.T) {
	t.Parallel()
	control := NewLiveAvatarControlUsecase(
		&memoryLiveAvatarRepo{},
		&fakeLiveAvatarProvider{},
		&fakeLiveAvatarTransport{},
		nil,
		LiveAvatarControlOptions{Enabled: true, Configured: true, SandboxDefault: true},
	)
	health := control.Health(context.Background())
	if !health.OK || !health.Configured || !health.SandboxDefault {
		t.Fatalf("sandbox renderer should be ready with a provider API key: %#v", health)
	}
	if health.LLMConfigured || health.TTSConfigured {
		t.Fatalf("speech pipeline should remain unavailable: %#v", health)
	}
}

func TestLiveAvatarControlChatUsesLLMThenTTS(t *testing.T) {
	t.Parallel()
	repo := &memoryLiveAvatarRepo{session: &domain.LiveAvatarSession{
		ID:              "db-session",
		TenantID:        "tenant",
		StreamSessionID: "stream",
		Status:          domain.LiveAvatarSessionStatusActive,
		ConnectionState: domain.LiveAvatarConnectionConnected,
	}}
	transport := &fakeLiveAvatarTransport{connected: true}
	control := NewLiveAvatarControlUsecase(
		repo,
		&fakeLiveAvatarProvider{},
		transport,
		fakeLiveAvatarPipeline{},
		LiveAvatarControlOptions{Enabled: true, Configured: true},
	)
	result, err := control.Chat(context.Background(), "tenant", "stream", domain.LiveAvatarChatRequest{Message: "Xin chào"})
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if result.Reply != "Câu trả lời an toàn" || result.EventID != "speak-event" || len(transport.pcm) == 0 {
		t.Fatalf("unexpected chat result: %#v", result)
	}
}

func TestSanitizeLiveAvatarProviderErrorDropsProviderMessage(t *testing.T) {
	got := sanitizeLiveAvatarError(&LiveAvatarProviderError{
		StatusCode: http.StatusUnauthorized,
		Message:    "credential-should-not-be-retained",
	})
	if strings.Contains(got, "credential-should-not-be-retained") {
		t.Fatalf("provider message leaked into persisted error: %q", got)
	}
}
