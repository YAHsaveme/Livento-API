package usecase

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/youtubeapi"
)

type fakeLiveCommentBindingRepository struct {
	binding           *domain.LiveCommentBinding
	claimed           bool
	ensured           bool
	ensuredBoundAt    time.Time
	boundLiveID       string
	boundChatID       string
	boundAt           time.Time
	completedCursor   string
	completedInterval time.Duration
	backoffCode       string
	backoffAt         time.Time
	authCode          string
	endedReason       string
	quarantines       []domain.FacebookCommentQuarantine
	quarantineFence   domain.FacebookCommentIntakeFence
	quarantineErr     error
}

func (r *fakeLiveCommentBindingRepository) EnsureEligibleYouTubeBindings(context.Context, time.Time, int) (int64, error) {
	r.ensured = true
	return 1, nil
}

func (r *fakeLiveCommentBindingRepository) EnsureEligibleFacebookBindings(_ context.Context, _, boundAt time.Time, _ int) (int64, error) {
	r.ensured = true
	r.ensuredBoundAt = boundAt
	return 1, nil
}

func (r *fakeLiveCommentBindingRepository) EnsureEligibleTwitchBindings(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

func (r *fakeLiveCommentBindingRepository) ClaimDue(context.Context, string, time.Time, time.Time) (*domain.LiveCommentBinding, string, error) {
	if r.claimed || r.binding == nil {
		return nil, "", nil
	}
	r.claimed = true
	copy := *r.binding
	return &copy, "claim-1", nil
}

func (r *fakeLiveCommentBindingRepository) ClaimFacebookDue(context.Context, string, time.Time, time.Time) (*domain.LiveCommentBinding, string, error) {
	if r.claimed || r.binding == nil {
		return nil, "", nil
	}
	r.claimed = true
	copy := *r.binding
	return &copy, "claim-1", nil
}

func (r *fakeLiveCommentBindingRepository) ClaimTwitchRegistrationDue(context.Context, string, time.Time, time.Time) (*domain.LiveCommentBinding, string, error) {
	return nil, "", nil
}

func (r *fakeLiveCommentBindingRepository) BindDiscoveredChat(_ context.Context, _, _, liveID, chatID string, boundAt time.Time) error {
	r.boundLiveID, r.boundChatID, r.boundAt = liveID, chatID, boundAt
	return nil
}

func (r *fakeLiveCommentBindingRepository) RegisterProviderSubscription(context.Context, string, string, string, string, string, time.Time, time.Time) error {
	return nil
}

func (r *fakeLiveCommentBindingRepository) ConfirmProviderSubscription(context.Context, string, string, string, string, time.Time) (*domain.LiveCommentBinding, error) {
	return nil, domain.ErrProviderSubscriptionNotFound
}

func (r *fakeLiveCommentBindingRepository) ResolveProviderCommentBinding(context.Context, string, string, string, string, time.Time) (*domain.LiveCommentBinding, error) {
	return nil, domain.ErrProviderSubscriptionNotFound
}

func (r *fakeLiveCommentBindingRepository) MarkProviderSubscriptionRevoked(context.Context, string, string, string, string, time.Time) error {
	return nil
}

func (r *fakeLiveCommentBindingRepository) CompletePoll(_ context.Context, _, _, cursor string, interval time.Duration, _ time.Time) error {
	r.completedCursor, r.completedInterval = cursor, interval
	return nil
}

func (r *fakeLiveCommentBindingRepository) CompleteFacebookPoll(ctx context.Context, bindingID, claimToken, cursor string, interval time.Duration, completedAt time.Time) error {
	return r.CompletePoll(ctx, bindingID, claimToken, cursor, interval, completedAt)
}

func (r *fakeLiveCommentBindingRepository) MarkBackoff(_ context.Context, _, _, code string, next time.Time) error {
	r.backoffCode, r.backoffAt = code, next
	return nil
}

func (r *fakeLiveCommentBindingRepository) MarkAuthRequired(_ context.Context, _, _, code string, _ time.Time) error {
	r.authCode = code
	return nil
}

func (r *fakeLiveCommentBindingRepository) MarkEnded(_ context.Context, _, _, reason string, _ time.Time) error {
	r.endedReason = reason
	return nil
}

func (r *fakeLiveCommentBindingRepository) QuarantineFacebookComment(_ context.Context, fence domain.FacebookCommentIntakeFence, comment domain.FacebookCommentQuarantine, _ time.Time) error {
	r.quarantineFence = fence
	if r.quarantineErr != nil {
		return r.quarantineErr
	}
	r.quarantines = append(r.quarantines, comment)
	return nil
}

type fakeCollectorTokenProvider struct {
	token string
	err   error
}

func (p *fakeCollectorTokenProvider) EnsureAccessToken(context.Context, string, string, string, time.Duration) (string, error) {
	return p.token, p.err
}

type fakeYouTubeLiveAPI struct {
	broadcasts  []youtubeapi.LiveBroadcast
	page        *youtubeapi.LiveChatPage
	discoverErr error
	pollErr     error
	pollChatID  string
	pollCursor  string
}

func (a *fakeYouTubeLiveAPI) ListActiveBroadcasts(context.Context, string) ([]youtubeapi.LiveBroadcast, error) {
	return a.broadcasts, a.discoverErr
}

func (a *fakeYouTubeLiveAPI) ListLiveChatMessages(_ context.Context, _, liveChatID, cursor string) (*youtubeapi.LiveChatPage, error) {
	a.pollChatID, a.pollCursor = liveChatID, cursor
	return a.page, a.pollErr
}

type fakeCanonicalChatIngestor struct {
	requests      []domain.ChatMessageRequest
	err           error
	facebookErr   error
	facebookFence domain.FacebookCommentIntakeFence
}

func (i *fakeCanonicalChatIngestor) IngestChatMessage(_ context.Context, request domain.ChatMessageRequest) (*domain.IngestionResult, error) {
	if i.err != nil {
		return nil, i.err
	}
	i.requests = append(i.requests, request)
	return &domain.IngestionResult{Status: "accepted"}, nil
}

func (i *fakeCanonicalChatIngestor) IngestFacebookChatMessage(_ context.Context, request domain.ChatMessageRequest, fence domain.FacebookCommentIntakeFence) (*domain.IngestionResult, error) {
	i.facebookFence = fence
	if i.facebookErr != nil {
		return nil, i.facebookErr
	}
	return i.IngestChatMessage(context.Background(), request)
}

func TestYouTubeCollectorDiscoversBindingFiltersHistoryAndPersistsCursor(t *testing.T) {
	now := time.Date(2026, 8, 24, 2, 0, 0, 0, time.UTC)
	repository := &fakeLiveCommentBindingRepository{binding: youtubeBinding()}
	api := &fakeYouTubeLiveAPI{
		broadcasts: []youtubeapi.LiveBroadcast{{ID: "broadcast-1", LiveChatID: "chat-1"}},
		page: &youtubeapi.LiveChatPage{
			NextPageToken: "cursor-2", PollingInterval: 2500 * time.Millisecond,
			Messages: []youtubeapi.LiveChatMessage{
				{ID: "stale", PublishedAt: now.Add(-time.Minute), HasDisplayContent: true, TextMessage: "Tin cũ"},
				{ID: "fresh", Type: "textMessageEvent", PublishedAt: now, HasDisplayContent: true, TextMessage: "Giá bao nhiêu?", AuthorChannelID: "viewer-1", AuthorDisplayName: "Mai"},
				{ID: "blank", PublishedAt: now, HasDisplayContent: false},
			},
		},
	}
	ingestor := &fakeCanonicalChatIngestor{}
	collector := testYouTubeCollector(repository, api, ingestor, &fakeCollectorTokenProvider{token: "access"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatalf("runCycle() error = %v", err)
	}
	if !repository.ensured || repository.boundLiveID != "broadcast-1" || repository.boundChatID != "chat-1" {
		t.Fatalf("binding discovery = %v/%q/%q", repository.ensured, repository.boundLiveID, repository.boundChatID)
	}
	if len(ingestor.requests) != 1 {
		t.Fatalf("ingested requests = %d", len(ingestor.requests))
	}
	request := ingestor.requests[0]
	if request.EventID != "fresh" || request.PlatformConnectionID != "connection-1" || request.PlatformAccountID != "channel-1" || request.SessionID != "session-1" {
		t.Fatalf("canonical request = %#v", request)
	}
	if request.Metadata["source"] != "youtube_api" || request.Metadata["youtube_live_chat_id"] != "chat-1" {
		t.Fatalf("canonical metadata = %#v", request.Metadata)
	}
	if repository.completedCursor != "cursor-2" || repository.completedInterval != 2500*time.Millisecond {
		t.Fatalf("cursor/interval = %q/%v", repository.completedCursor, repository.completedInterval)
	}
}

func TestYouTubeCollectorRequiresConfiguredBroadcastWhenSessionHasExternalID(t *testing.T) {
	now := time.Date(2026, 8, 24, 2, 0, 0, 0, time.UTC)
	binding := youtubeBinding()
	binding.SessionExternalLiveID = "expected-broadcast"
	repository := &fakeLiveCommentBindingRepository{binding: binding}
	api := &fakeYouTubeLiveAPI{broadcasts: []youtubeapi.LiveBroadcast{{ID: "other-broadcast", LiveChatID: "chat-2"}}}
	collector := testYouTubeCollector(repository, api, &fakeCanonicalChatIngestor{}, &fakeCollectorTokenProvider{token: "access"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.backoffCode != "configured_broadcast_not_active" || repository.boundChatID != "" {
		t.Fatalf("backoff/binding = %q/%q", repository.backoffCode, repository.boundChatID)
	}
}

func TestYouTubeCollectorMarksAuthorizationRequiredWithoutLeakingProviderWork(t *testing.T) {
	now := time.Date(2026, 8, 24, 2, 0, 0, 0, time.UTC)
	repository := &fakeLiveCommentBindingRepository{binding: youtubeBinding()}
	api := &fakeYouTubeLiveAPI{}
	collector := testYouTubeCollector(repository, api, &fakeCanonicalChatIngestor{}, &fakeCollectorTokenProvider{err: domain.ErrPlatformAuthorizationRequired}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.authCode != "authorization_required" || api.pollChatID != "" {
		t.Fatalf("auth code/poll = %q/%q", repository.authCode, api.pollChatID)
	}
}

func TestYouTubeCollectorEndsExplicitlyEndedChat(t *testing.T) {
	now := time.Date(2026, 8, 24, 2, 0, 0, 0, time.UTC)
	binding := youtubeBinding()
	binding.ExternalLiveID, binding.ExternalChatID = "broadcast-1", "chat-1"
	repository := &fakeLiveCommentBindingRepository{binding: binding}
	api := &fakeYouTubeLiveAPI{pollErr: &youtubeapi.APIError{StatusCode: http.StatusForbidden, Reason: "liveChatEnded"}}
	collector := testYouTubeCollector(repository, api, &fakeCanonicalChatIngestor{}, &fakeCollectorTokenProvider{token: "access"}, now)

	if err := collector.runCycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.endedReason != "liveChatEnded" || repository.backoffCode != "" {
		t.Fatalf("ended/backoff = %q/%q", repository.endedReason, repository.backoffCode)
	}
}

func TestExponentialCollectorBackoffIsBounded(t *testing.T) {
	if got := exponentialCollectorBackoff(0, 2*time.Second, time.Minute); got != 2*time.Second {
		t.Fatalf("first backoff = %v", got)
	}
	if got := exponentialCollectorBackoff(20, 2*time.Second, time.Minute); got != time.Minute {
		t.Fatalf("bounded backoff = %v", got)
	}
}

func TestYouTubeChatRequestUsesCollectorClockWhenProviderTimestampIsMissing(t *testing.T) {
	now := time.Date(2026, 8, 24, 3, 0, 0, 0, time.UTC)
	request := youtubeChatRequest(youtubeBinding(), youtubeapi.LiveChatMessage{
		ID:                "message-1",
		HasDisplayContent: true,
		TextMessage:       "Xin chào",
	}, now)
	if request.Timestamp != now.Format(time.RFC3339Nano) {
		t.Fatalf("timestamp = %q", request.Timestamp)
	}
}

func testYouTubeCollector(
	repository domain.LiveCommentBindingRepository,
	api YouTubeLiveAPI,
	ingestor CanonicalChatIngestor,
	tokens PlatformAccessTokenProvider,
	now time.Time,
) *YouTubeCommentCollector {
	return NewYouTubeCommentCollector(repository, tokens, api, ingestor, nil, YouTubeCommentCollectorOptions{
		Enabled: true, WorkerID: "worker-1", ScanInterval: time.Second, LeaseDuration: 5 * time.Minute,
		InitialHistoryGrace: 10 * time.Second, DiscoveryRetry: 15 * time.Second,
		MinBackoff: time.Second, MaxBackoff: time.Minute, BindingScanLimit: 10, BatchSize: 5,
	}, catalogClock{now: now})
}

func youtubeBinding() *domain.LiveCommentBinding {
	return &domain.LiveCommentBinding{
		ID: "binding-1", TenantID: "tenant-1", SessionID: "session-1",
		PlatformConnectionID: "connection-1", Platform: domain.PlatformYouTube,
		ExternalAccountID: "channel-1", State: domain.LiveCommentBindingDiscovering,
	}
}
