package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type commentRelayRepositoryStub struct {
	created          domain.CommentRelayGrant
	createdTokenHash string
	resolved         *domain.ResolvedCommentRelayGrant
	resolveErr       error
	resolveCalls     int
}

func (r *commentRelayRepositoryStub) CreateCommentRelayGrant(
	_ context.Context,
	grant domain.CommentRelayGrant,
	tokenHash string,
	_ int,
) (*domain.CommentRelayGrant, error) {
	r.created = grant
	r.createdTokenHash = tokenHash
	return &grant, nil
}

func (r *commentRelayRepositoryStub) ListCommentRelayGrants(context.Context, string, string) ([]domain.CommentRelayGrant, error) {
	return nil, nil
}

func (r *commentRelayRepositoryStub) RevokeCommentRelayGrant(context.Context, string, string, string, string, time.Time) error {
	return nil
}

func (r *commentRelayRepositoryStub) ResolveCommentRelayGrant(context.Context, string, time.Time) (*domain.ResolvedCommentRelayGrant, error) {
	r.resolveCalls++
	if r.resolveErr != nil {
		return nil, r.resolveErr
	}
	return r.resolved, nil
}

type commentRelayRateLimiterStub struct {
	allowed bool
	keys    []string
}

func (r *commentRelayRateLimiterStub) Allow(_ context.Context, key string, _ int, _ time.Duration) (bool, error) {
	r.keys = append(r.keys, key)
	return r.allowed, nil
}

type commentRelayIngestionStub struct {
	request domain.ChatMessageRequest
	calls   int
}

func (i *commentRelayIngestionStub) IngestChatMessage(_ context.Context, req domain.ChatMessageRequest) (*domain.IngestionResult, error) {
	i.calls++
	i.request = req
	return &domain.IngestionResult{Status: "accepted"}, nil
}

func TestCommentRelayCreateStoresOnlyTokenHash(t *testing.T) {
	repository := &commentRelayRepositoryStub{}
	service := newCommentRelayTestService(t, repository, &commentRelayRateLimiterStub{allowed: true}, &commentRelayIngestionStub{})
	now := time.Date(2026, 8, 24, 10, 0, 0, 0, time.UTC)
	service.now = func() time.Time { return now }
	service.random = func(buffer []byte) (int, error) {
		for index := range buffer {
			buffer[index] = byte(index + 1)
		}
		return len(buffer), nil
	}

	created, err := service.Create(context.Background(), "tenant-1", "4a21f0ba-9b3f-4b0f-9c0c-9d23c851b42a", "user-1", domain.CreateCommentRelayGrantRequest{
		Label:            "OBS máy bán hàng",
		ExpiresInMinutes: 60,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if !validCommentRelayToken(created.Token) {
		t.Fatalf("created token is not a valid relay capability: %q", created.Token)
	}
	if repository.createdTokenHash == "" || repository.createdTokenHash == created.Token {
		t.Fatal("repository must receive only a one-way token digest")
	}
	if repository.createdTokenHash != hashCommentRelayToken(created.Token) {
		t.Fatal("repository token digest does not match the returned one-time credential")
	}
	if repository.created.ExpiresAt != now.Add(time.Hour) {
		t.Fatalf("expires_at = %s, want %s", repository.created.ExpiresAt, now.Add(time.Hour))
	}
	if created.IngestPath != "/api/v1/comment-relay/messages" {
		t.Fatalf("ingest_path = %q", created.IngestPath)
	}
}

func TestCommentRelayIngestDerivesTenantAndSessionFromGrant(t *testing.T) {
	repository := &commentRelayRepositoryStub{resolved: &domain.ResolvedCommentRelayGrant{
		GrantID:   "96bd9054-f925-4831-bdb0-b0b9fa81aebc",
		TenantID:  "tenant-server-owned",
		SessionID: "session-server-owned",
	}}
	rateLimiter := &commentRelayRateLimiterStub{allowed: true}
	ingestion := &commentRelayIngestionStub{}
	service := newCommentRelayTestService(t, repository, rateLimiter, ingestion)
	token := "lcr_AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA" // gitleaks:allow -- deterministic test fixture

	_, err := service.Ingest(context.Background(), token, domain.CommentRelayMessageRequest{
		ExternalMessageID: "provider-message-42",
		UserID:            "viewer-9",
		UserName:          "Khách hàng",
		Text:              "Sản phẩm còn hàng không?",
		Source:            "tiktok_studio_companion",
	})
	if err != nil {
		t.Fatalf("Ingest() error = %v", err)
	}
	if ingestion.request.TenantID != "tenant-server-owned" || ingestion.request.SessionID != "session-server-owned" {
		t.Fatalf("ingestion scope = %q/%q", ingestion.request.TenantID, ingestion.request.SessionID)
	}
	if ingestion.request.Platform != domain.PlatformAPI {
		t.Fatalf("platform = %q, want server-bound API placeholder", ingestion.request.Platform)
	}
	if ingestion.request.Metadata["source"] != "tiktok_studio_companion" {
		t.Fatalf("source metadata = %#v", ingestion.request.Metadata["source"])
	}
	if len(rateLimiter.keys) != 2 || rateLimiter.keys[0] != repository.resolved.GrantID+":second" {
		t.Fatalf("rate-limit keys = %#v; raw token or digest must not be used as a Redis key", rateLimiter.keys)
	}
}

func TestCommentRelayRejectsMalformedCredentialBeforeStorageLookup(t *testing.T) {
	repository := &commentRelayRepositoryStub{}
	ingestion := &commentRelayIngestionStub{}
	service := newCommentRelayTestService(t, repository, &commentRelayRateLimiterStub{allowed: true}, ingestion)

	_, err := service.Ingest(context.Background(), "not-a-relay-token", domain.CommentRelayMessageRequest{
		ExternalMessageID: "message-1",
		Text:              "Xin chào",
	})
	if !errors.Is(err, domain.ErrCommentRelayGrantNotFound) {
		t.Fatalf("Ingest() error = %v, want grant not found", err)
	}
	if repository.resolveCalls != 0 || ingestion.calls != 0 {
		t.Fatalf("resolve calls = %d, ingestion calls = %d", repository.resolveCalls, ingestion.calls)
	}
}

func newCommentRelayTestService(
	t *testing.T,
	repository domain.CommentRelayGrantRepository,
	rateLimiter domain.CommentRelayRateLimiter,
	ingestion CommentRelayIngestion,
) *CommentRelayService {
	t.Helper()
	service, err := NewCommentRelayService(repository, rateLimiter, ingestion, CommentRelayOptions{})
	if err != nil {
		t.Fatalf("NewCommentRelayService() error = %v", err)
	}
	return service
}
