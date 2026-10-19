package usecase

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type fakeAvatarCatalogRepository struct {
	catalog      *domain.AvatarCatalog
	listTenantID string
}

func (r *fakeAvatarCatalogRepository) GetAvatarCatalogForHostConfig(context.Context, string, string) (*domain.AvatarCatalog, error) {
	return r.catalog, nil
}

func (r *fakeAvatarCatalogRepository) ListEligibleActiveAvatarCatalog(_ context.Context, tenantID string) ([]*domain.AvatarCatalog, error) {
	r.listTenantID = tenantID
	return []*domain.AvatarCatalog{r.catalog}, nil
}

func TestAvatarCatalogUsecaseListsEligibleRowsForTrimmedTenant(t *testing.T) {
	repo := &fakeAvatarCatalogRepository{catalog: &domain.AvatarCatalog{Slug: "nhat-anh"}}
	rows, err := NewAvatarCatalogUsecase(repo).ListActive(context.Background(), " tenant-1 ")
	if err != nil {
		t.Fatal(err)
	}
	if repo.listTenantID != "tenant-1" || len(rows) != 1 || rows[0].Slug != "nhat-anh" {
		t.Fatalf("catalog list tenant=%q rows=%#v", repo.listTenantID, rows)
	}
}

type catalogAvatarRepository struct {
	*memoryRuntimeControlRepo
	catalog                    *domain.AvatarCatalog
	lookupTenant, lookupConfig string
}

func (r *catalogAvatarRepository) GetAvatarCatalogForHostConfig(_ context.Context, tenantID, configID string) (*domain.AvatarCatalog, error) {
	r.lookupTenant, r.lookupConfig = tenantID, configID
	return r.catalog, nil
}

func (r *catalogAvatarRepository) ListEligibleActiveAvatarCatalog(context.Context, string) ([]*domain.AvatarCatalog, error) {
	return nil, nil
}

type catalogStartProvider struct {
	*trackingRuntimeProvider
	received *RuntimeAvatarCatalogStart
}

func (p *catalogStartProvider) StartRuntimeSessionWithAvatarCatalog(ctx context.Context, avatarID string, sandbox bool, avatar RuntimeAvatarCatalogStart) (AIRuntimeProviderSessionStart, error) {
	p.received = &avatar
	return p.StartRuntimeSession(ctx, avatarID, sandbox)
}

func (p *catalogStartProvider) StartRuntimeExecutionWithAvatarCatalog(ctx context.Context, avatarID string, sandbox bool, _ executioncontract.Identity, _ bool, avatar RuntimeAvatarCatalogStart) (AIRuntimeProviderSessionStart, error) {
	p.received = &avatar
	return p.StartRuntimeSession(ctx, avatarID, sandbox)
}

func TestAIRuntimeStartResolvesHostConfigAvatarCatalog(t *testing.T) {
	sessions := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "stream-1", AIHostID: "host-1", AIHostConfigID: "config-1", StreamStatus: "preparing",
	}}
	avatars := &catalogAvatarRepository{memoryRuntimeControlRepo: sessions, catalog: &domain.AvatarCatalog{
		Kind: "lemonslice_agent", ProviderRef: "agent_093d2f9535db94ef", VoiceID: "Hải Đăng", TTSTempo: 0.92,
	}}
	provider := &catalogStartProvider{trackingRuntimeProvider: &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}}
	control := NewAIRuntimeControlUsecase(sessions, avatars, provider, AIRuntimeControlOptions{})

	if _, err := control.StartSession(context.Background(), "tenant-1", "stream-1", "actor", "key", domain.StartAIRuntimeSessionRequest{}); err != nil {
		t.Fatal(err)
	}
	if avatars.lookupTenant != "tenant-1" || avatars.lookupConfig != "config-1" {
		t.Fatalf("catalog lookup tenant=%q config=%q", avatars.lookupTenant, avatars.lookupConfig)
	}
	if provider.received == nil || provider.received.AvatarProvider != "lemonslice" || provider.received.AvatarAgentID != "agent_093d2f9535db94ef" || provider.received.AvatarImageURL != "" || provider.received.VoiceID != "Hải Đăng" || provider.received.TTSTempo != 0.92 {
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
		if body["avatar_provider"] != "lemonslice" || body["avatar_agent_id"] != "agent_093d2f9535db94ef" || body["avatar_image_url"] != nil || body["voice_id"] != "Hải Đăng" || body["tts_tempo"] != 0.92 {
			t.Fatalf("catalog request body = %#v", body)
		}
		_, _ = w.Write([]byte(`{"session_id":"runtime-1"}`))
	}))
	defer server.Close()

	client := NewHTTPAIRuntimeClient(server.URL, "viewer", time.Second, nil)
	if _, err := client.StartRuntimeSessionWithAvatarCatalog(context.Background(), "", true, RuntimeAvatarCatalogStart{
		AvatarProvider: "lemonslice", AvatarAgentID: "agent_093d2f9535db94ef", VoiceID: "Hải Đăng", TTSTempo: 0.92,
	}); err != nil {
		t.Fatal(err)
	}
}
