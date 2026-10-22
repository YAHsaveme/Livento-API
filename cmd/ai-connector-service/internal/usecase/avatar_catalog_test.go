package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type fakeAvatarCatalogRepository struct {
	catalog      *domain.AvatarCatalog
	listTenantID string
}

func (r *fakeAvatarCatalogRepository) GetAvatarCatalogForHostConfig(context.Context, string, string, string) (*domain.AvatarCatalog, error) {
	return r.catalog, nil
}

func (r *fakeAvatarCatalogRepository) ListVisibleAvatarCatalog(_ context.Context, tenantID string) ([]*domain.AvatarCatalog, error) {
	r.listTenantID = tenantID
	return []*domain.AvatarCatalog{r.catalog}, nil
}

func TestAvatarCatalogUsecaseListsPublicRowsForTrimmedTenant(t *testing.T) {
	repo := &fakeAvatarCatalogRepository{catalog: &domain.AvatarCatalog{Slug: "nhat-anh", ProviderRef: "agent_secret", MinPlanCode: "pro"}}
	rows, err := NewAvatarCatalogUsecase(repo).ListVisible(context.Background(), " tenant-1 ")
	if err != nil {
		t.Fatal(err)
	}
	if repo.listTenantID != "tenant-1" || len(rows) != 1 || rows[0].Slug != "nhat-anh" {
		t.Fatalf("catalog list tenant=%q rows=%#v", repo.listTenantID, rows)
	}
	if rows[0].Eligible || rows[0].LockedReason != "plan_required" {
		t.Fatalf("an unreached plan must come back locked: %#v", rows[0])
	}
	if raw, _ := json.Marshal(rows[0]); strings.Contains(string(raw), "agent_secret") || strings.Contains(string(raw), "pro") {
		t.Fatalf("public row leaks internals: %s", raw)
	}
}

type catalogAvatarRepository struct {
	*memoryRuntimeControlRepo
	catalog                                      *domain.AvatarCatalog
	lookupTenant, lookupConfig, lookupCastAvatar string
}

func (r *catalogAvatarRepository) GetAvatarCatalogForHostConfig(_ context.Context, tenantID, configID, castAvatarID string) (*domain.AvatarCatalog, error) {
	r.lookupTenant, r.lookupConfig, r.lookupCastAvatar = tenantID, configID, castAvatarID
	return r.catalog, nil
}

func (r *catalogAvatarRepository) ListVisibleAvatarCatalog(context.Context, string) ([]*domain.AvatarCatalog, error) {
	return nil, nil
}

type catalogStartProvider struct {
	*trackingRuntimeProvider
	received *RuntimeAvatarCatalogStart
}

func (p *catalogStartProvider) StartRuntimeSessionWithAvatarCatalog(ctx context.Context, avatarID string, sandbox bool, avatar RuntimeAvatarCatalogStart) (AIRuntimeProviderSessionStart, error) {
	p.received = &avatar
	started, err := p.StartRuntimeSession(ctx, avatarID, sandbox)
	started.AvatarOverrideApplied = true
	return started, err
}

func (p *catalogStartProvider) StartRuntimeExecutionWithAvatarCatalog(ctx context.Context, avatarID string, sandbox bool, _ executioncontract.Identity, _ bool, avatar RuntimeAvatarCatalogStart) (AIRuntimeProviderSessionStart, error) {
	p.received = &avatar
	started, err := p.StartRuntimeSession(ctx, avatarID, sandbox)
	started.AvatarOverrideApplied = true
	return started, err
}

func TestAIRuntimeStartResolvesHostConfigAvatarCatalog(t *testing.T) {
	sessions := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
	}}
	avatars := &catalogAvatarRepository{memoryRuntimeControlRepo: sessions, catalog: &domain.AvatarCatalog{
		Kind: "lemonslice_agent", ProviderRef: "agent_093d2f9535db94ef", SuggestedVoiceID: "Hải Đăng", HostVoiceID: "Trúc Ly",
	}}
	provider := &catalogStartProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}}
	control := NewAIRuntimeControlUsecase(sessions, avatars, provider, AIRuntimeControlOptions{})

	if _, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", domain.StartAIRuntimeSessionRequest{}); err != nil {
		t.Fatal(err)
	}
	if avatars.lookupTenant != "tenant-1" || avatars.lookupConfig != "config-1" {
		t.Fatalf("catalog lookup tenant=%q config=%q", avatars.lookupTenant, avatars.lookupConfig)
	}
	if provider.received == nil || provider.received.AvatarProvider != "lemonslice" || provider.received.AvatarAgentID != "agent_093d2f9535db94ef" || provider.received.AvatarImageURL != "" || provider.received.VoiceID != "Trúc Ly" {
		t.Fatalf("catalog start fields = %#v", provider.received)
	}
}

func TestHTTPAIRuntimeClientSendsAvatarCatalogStartContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/sessions" {
			t.Fatalf("request %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["avatar_provider"] != "lemonslice" || body["avatar_agent_id"] != "agent_093d2f9535db94ef" || body["avatar_image_url"] != nil || body["voice_id"] != "Hải Đăng" || body["tts_tempo"] != nil {
			t.Fatalf("catalog request body = %#v", body)
		}
		if r.Header.Get("X-Livento-Internal-Token") != "internal-secret" {
			t.Fatalf("internal token header = %q", r.Header.Get("X-Livento-Internal-Token"))
		}
		_, _ = w.Write([]byte(`{"session_id":"runtime-1","avatar_override_applied":true}`))
	}))
	defer server.Close()

	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: server.URL, ViewerKey: "viewer", InternalToken: "internal-secret", Timeout: time.Second})
	if _, err := client.StartRuntimeSessionWithAvatarCatalog(context.Background(), "", true, RuntimeAvatarCatalogStart{
		AvatarProvider: "lemonslice", AvatarAgentID: "agent_093d2f9535db94ef", VoiceID: "Hải Đăng",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPAIRuntimeClientRefusesCatalogStartWithoutInternalToken(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer server.Close()
	client := NewHTTPAIRuntimeClient(server.URL, "viewer", time.Second, nil)
	_, err := client.StartRuntimeSessionWithAvatarCatalog(context.Background(), "", true, RuntimeAvatarCatalogStart{
		AvatarProvider: "lemonslice", AvatarAgentID: "agent_093d2f9535db94ef",
	})
	if !errors.Is(err, domain.ErrValidation) || called {
		t.Fatalf("err=%v called=%v, want a validation error before any request", err, called)
	}
}

func TestCatalogRuntimeStartVoiceFallsBackToSuggested(t *testing.T) {
	start := catalogRuntimeStart(&domain.AvatarCatalog{Kind: "lemonslice_agent", ProviderRef: "agent_x", SuggestedVoiceID: "Hải Đăng"})
	if start == nil || start.VoiceID != "Hải Đăng" {
		t.Fatalf("start=%#v", start)
	}
	start = catalogRuntimeStart(&domain.AvatarCatalog{Kind: "lemonslice_agent", ProviderRef: "agent_x", SuggestedVoiceID: "Hải Đăng", HostVoiceID: " Trúc Ly "})
	if start == nil || start.VoiceID != "Trúc Ly" {
		t.Fatalf("host voice must win: %#v", start)
	}
}

func TestAIRuntimeStartRefusesCatalogHostOnRuntimeWithoutCatalogSupport(t *testing.T) {
	sessions := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
	}}
	avatars := &catalogAvatarRepository{memoryRuntimeControlRepo: sessions, catalog: &domain.AvatarCatalog{
		Kind: "lemonslice_agent", ProviderRef: "agent_093d2f9535db94ef", SuggestedVoiceID: "Hải Đăng",
	}}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	control := NewAIRuntimeControlUsecase(sessions, avatars, provider, AIRuntimeControlOptions{})

	_, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", domain.StartAIRuntimeSessionRequest{})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want a validation error instead of starting with the default avatar", err)
	}
}

type unacknowledgedCatalogProvider struct{ *catalogStartProvider }

func (p *unacknowledgedCatalogProvider) StartRuntimeSessionWithAvatarCatalog(ctx context.Context, avatarID string, sandbox bool, avatar RuntimeAvatarCatalogStart) (AIRuntimeProviderSessionStart, error) {
	return p.trackingRuntimeProvider.StartRuntimeSession(ctx, avatarID, sandbox)
}

func TestAIRuntimeStartFailsWhenRuntimeDoesNotAcknowledgeCatalogOverride(t *testing.T) {
	sessions := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
	}}
	avatars := &catalogAvatarRepository{memoryRuntimeControlRepo: sessions, catalog: &domain.AvatarCatalog{
		Kind: "lemonslice_agent", ProviderRef: "agent_093d2f9535db94ef", SuggestedVoiceID: "Hải Đăng",
	}}
	provider := &unacknowledgedCatalogProvider{&catalogStartProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}}}
	control := NewAIRuntimeControlUsecase(sessions, avatars, provider, AIRuntimeControlOptions{})
	if _, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", domain.StartAIRuntimeSessionRequest{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want a validation error for an unacknowledged override", err)
	}
}

func TestAIRuntimeStartPassesTheSessionsOwnAvatarAndVoice(t *testing.T) {
	sessions := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
		Cast: []domain.AIRuntimeCastMember{{
			AIHostID: "host-1", AIHostConfigID: "config-1", Role: "primary", Position: 0,
			AvatarCatalogID: "11111111-1111-4111-8111-111111111111", VoiceID: "Trúc Ly",
		}},
	}}
	avatars := &catalogAvatarRepository{memoryRuntimeControlRepo: sessions, catalog: &domain.AvatarCatalog{
		Kind: "lemonslice_agent", ProviderRef: "agent_908a2978a90d7026", SuggestedVoiceID: "Hải Đăng", HostVoiceID: "host-voice",
	}}
	provider := &catalogStartProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}}
	control := NewAIRuntimeControlUsecase(sessions, avatars, provider, AIRuntimeControlOptions{})
	if _, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", domain.StartAIRuntimeSessionRequest{}); err != nil {
		t.Fatal(err)
	}
	if avatars.lookupCastAvatar != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("the cast member's avatar must be looked up, got %q", avatars.lookupCastAvatar)
	}
	if provider.received == nil || provider.received.VoiceID != "Trúc Ly" || provider.received.AvatarAgentID != "agent_908a2978a90d7026" {
		t.Fatalf("session avatar/voice must win: %#v", provider.received)
	}
}
