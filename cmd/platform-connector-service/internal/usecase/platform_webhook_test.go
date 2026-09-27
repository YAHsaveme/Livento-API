package usecase

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
)

func TestPlatformWebhookVerifyFacebookChallenge(t *testing.T) {
	uc := newTestPlatformWebhookUsecase(&fakePlatformRepo{}, config.PlatformWebhookConfig{
		FacebookWebhookVerifyToken: "verify-token",
	})

	challenge, err := uc.VerifyChallenge(context.Background(), domain.WebhookChallengeRequest{
		Platform:    domain.PlatformFacebook,
		Mode:        "subscribe",
		Challenge:   "challenge-value",
		VerifyToken: "verify-token",
	})
	if err != nil {
		t.Fatalf("VerifyChallenge() error = %v", err)
	}
	if challenge != "challenge-value" {
		t.Fatalf("unexpected challenge: %s", challenge)
	}
}

func TestPlatformWebhookReceiveFacebook(t *testing.T) {
	repo := &fakePlatformRepo{}
	uc := newTestPlatformWebhookUsecase(repo, config.PlatformWebhookConfig{
		FacebookAppSecret: "facebook-secret",
	})

	body := []byte(`{"object":"page","entry":[{"id":"page_1","time":1710000000,"changes":[{"field":"feed","value":{"item":"post"}}]}]}`)
	err := uc.ReceiveWebhook(context.Background(), domain.PlatformFacebook, map[string][]string{
		"X-Hub-Signature-256": {facebookSignature("facebook-secret", body)},
	}, body)
	if err != nil {
		t.Fatalf("ReceiveWebhook() error = %v", err)
	}
	if len(repo.events) != 1 {
		t.Fatalf("expected one event, got %d", len(repo.events))
	}
	if repo.events[0].Platform != domain.PlatformFacebook || repo.events[0].EventType != "facebook.page.feed" {
		t.Fatalf("unexpected event: %+v", repo.events[0])
	}
}

func TestPlatformWebhookReceiveYouTube(t *testing.T) {
	repo := &fakePlatformRepo{}
	uc := newTestPlatformWebhookUsecase(repo, config.PlatformWebhookConfig{})

	body := []byte(`<feed xmlns:yt="http://www.youtube.com/xml/schemas/2015" xmlns="http://www.w3.org/2005/Atom">
  <link rel="self" href="https://www.youtube.com/xml/feeds/videos.xml?channel_id=CHANNEL_ID"/>
  <title>YouTube video feed</title>
  <updated>2026-06-18T00:00:00+00:00</updated>
  <entry>
    <id>yt:video:VIDEO_ID</id>
    <yt:videoId>VIDEO_ID</yt:videoId>
    <yt:channelId>CHANNEL_ID</yt:channelId>
    <title>Video title</title>
    <link rel="alternate" href="https://www.youtube.com/watch?v=VIDEO_ID"/>
    <published>2026-06-17T00:00:00+00:00</published>
    <updated>2026-06-18T00:00:00+00:00</updated>
  </entry>
</feed>`)
	if err := uc.ReceiveWebhook(context.Background(), domain.PlatformYouTube, nil, body); err != nil {
		t.Fatalf("ReceiveWebhook() error = %v", err)
	}
	if len(repo.events) != 1 {
		t.Fatalf("expected one event, got %d", len(repo.events))
	}
	if repo.events[0].Platform != domain.PlatformYouTube || repo.events[0].UserOpenID != "CHANNEL_ID" {
		t.Fatalf("unexpected event: %+v", repo.events[0])
	}
}

func TestPlatformWebhookReceiveTikTokAuthorizationRemoved(t *testing.T) {
	repo := &fakePlatformRepo{
		tokensByOpenID: map[string]*domain.StoredConnectionTokens{
			"open_1": {
				ConnectionID: "conn_1",
				TenantID:     "tenant_1",
				Status:       domain.ConnectionStatusActive,
			},
		},
	}
	uc := newTestPlatformWebhookUsecase(repo, config.PlatformWebhookConfig{
		TikTokClientSecret: "tiktok-secret",
	})

	body := []byte(`{"client_key":"client","event":"authorization.removed","create_time":1710000000,"user_openid":"open_1","content":"{\"reason\":1}"}`)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	headers := map[string][]string{
		"TikTok-Signature": {tiktokSignature("tiktok-secret", timestamp, body)},
	}

	if err := uc.ReceiveWebhook(context.Background(), domain.PlatformTikTok, headers, body); err != nil {
		t.Fatalf("ReceiveWebhook() error = %v", err)
	}
	if !repo.disconnected {
		t.Fatal("expected TikTok connection to be marked disconnected")
	}
	if len(repo.events) != 1 || repo.events[0].Platform != domain.PlatformTikTok {
		t.Fatalf("unexpected events: %+v", repo.events)
	}
	if repo.events[0].TenantID != "tenant_1" || repo.events[0].PlatformConnectionID != "conn_1" {
		t.Fatalf("server-resolved webhook ownership = %+v", repo.events[0])
	}
}

func TestPlatformWebhookRetriesFailedSideEffectWithoutDuplicatingInbox(t *testing.T) {
	repo := &fakePlatformRepo{
		tokensByOpenID: map[string]*domain.StoredConnectionTokens{
			"open_1": {ConnectionID: "conn_1", TenantID: "tenant_1", Status: domain.ConnectionStatusActive},
		},
		disconnectFailures: 1,
	}
	uc := newTestPlatformWebhookUsecase(repo, config.PlatformWebhookConfig{TikTokClientSecret: "tiktok-secret"})
	body := []byte(`{"client_key":"client","event":"authorization.removed","create_time":1710000000,"user_openid":"open_1","content":"{\"reason\":1}"}`)
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	headers := map[string][]string{"TikTok-Signature": {tiktokSignature("tiktok-secret", timestamp, body)}}

	if err := uc.ReceiveWebhook(context.Background(), domain.PlatformTikTok, headers, body); err == nil {
		t.Fatal("first ReceiveWebhook() error = nil, want transient side-effect failure")
	}
	if len(repo.events) != 1 || repo.webhookStates[repo.eventKey(repo.events[0])].status != domain.WebhookProcessingFailed {
		t.Fatalf("failed webhook was not retained for retry: events=%+v states=%+v", repo.events, repo.webhookStates)
	}
	if err := uc.ReceiveWebhook(context.Background(), domain.PlatformTikTok, headers, body); err != nil {
		t.Fatalf("retry ReceiveWebhook() error = %v", err)
	}
	state := repo.webhookStates[repo.eventKey(repo.events[0])]
	if len(repo.events) != 1 || state.status != domain.WebhookProcessingProcessed || state.attempt != 2 || !repo.disconnected {
		t.Fatalf("retry state = %+v, events=%d, disconnected=%v", state, len(repo.events), repo.disconnected)
	}
}

func TestPlatformWebhookReceiveTwitchEventSub(t *testing.T) {
	repo := &fakePlatformRepo{}
	bindingRepo := &fakeTwitchEventSubRepository{binding: &domain.LiveCommentBinding{
		ID: "binding-1", TenantID: "tenant-1", SessionID: "session-1",
		PlatformConnectionID: "connection-1", Platform: domain.PlatformTwitch,
		ExternalAccountID: "channel-1",
	}}
	ingestor := &fakeCanonicalChatIngestor{}
	uc := NewPlatformWebhookUsecaseWithBindings(
		repo, bindingRepo, ingestor,
		config.PlatformWebhookConfig{TwitchEventSubSecret: "twitch-secret"},
		slog.New(slog.NewTextHandler(io.Discard, nil)), fixedClock{},
	)
	body := []byte(`{"subscription":{"id":"provider-sub-1","status":"enabled","type":"channel.chat.message","version":"1","condition":{"broadcaster_user_id":"channel-1","user_id":"channel-1"}},"event":{"broadcaster_user_id":"channel-1","chatter_user_id":"viewer-1","chatter_user_login":"viewer","chatter_user_name":"Viewer","message_id":"chat-1","message":{"text":"Xin chao LIVENTO"},"message_type":"text"}}`)
	timestamp := fixedClock{}.Now().Add(-time.Minute).Format(time.RFC3339)
	messageID := "eventsub-1"
	mac := hmac.New(sha256.New, []byte("twitch-secret"))
	_, _ = mac.Write([]byte(messageID + timestamp))
	_, _ = mac.Write(body)
	headers := map[string][]string{
		"Twitch-Eventsub-Message-Id":        {messageID},
		"Twitch-Eventsub-Message-Timestamp": {timestamp},
		"Twitch-Eventsub-Message-Signature": {"sha256=" + hex.EncodeToString(mac.Sum(nil))},
		"Twitch-Eventsub-Message-Type":      {"notification"},
	}

	if err := uc.ReceiveWebhook(context.Background(), domain.PlatformTwitch, headers, body); err != nil {
		t.Fatalf("ReceiveWebhook() error = %v", err)
	}
	if len(repo.events) != 1 || repo.events[0].Platform != domain.PlatformTwitch || repo.events[0].UserOpenID != "channel-1" {
		t.Fatalf("unexpected events: %+v", repo.events)
	}
	if repo.events[0].TenantID != "tenant-1" || repo.events[0].PlatformConnectionID != "connection-1" || bindingRepo.resolvedID != "provider-sub-1" {
		t.Fatalf("callback was not exactly bound: event=%+v resolved=%q", repo.events[0], bindingRepo.resolvedID)
	}
	if len(ingestor.requests) != 1 || ingestor.requests[0].SessionID != "session-1" || ingestor.requests[0].Message != "Xin chao LIVENTO" {
		t.Fatalf("canonical Twitch ingestion = %+v", ingestor.requests)
	}
	if err := uc.ReceiveWebhook(context.Background(), domain.PlatformTwitch, headers, body); err != nil {
		t.Fatalf("duplicate ReceiveWebhook() error = %v", err)
	}
	if len(repo.events) != 1 {
		t.Fatalf("expected duplicate EventSub message to be skipped, got %d events", len(repo.events))
	}
}

func TestPlatformWebhookConfirmsOnlyServerRegisteredTwitchChallenge(t *testing.T) {
	repo := &fakePlatformRepo{}
	bindingRepo := &fakeTwitchEventSubRepository{binding: &domain.LiveCommentBinding{
		ExternalAccountID: "channel-1",
	}}
	uc := NewPlatformWebhookUsecaseWithBindings(
		repo, bindingRepo, &fakeCanonicalChatIngestor{},
		config.PlatformWebhookConfig{TwitchEventSubSecret: "twitch-secret"},
		slog.New(slog.NewTextHandler(io.Discard, nil)), fixedClock{},
	)
	body := []byte(`{"challenge":"challenge-value","subscription":{"id":"provider-sub-1","status":"webhook_callback_verification_pending","type":"channel.chat.message","version":"1","condition":{"broadcaster_user_id":"channel-1","user_id":"channel-1"}}}`)
	timestamp := fixedClock{}.Now().Add(-time.Minute).Format(time.RFC3339)
	messageID := "eventsub-verification"
	mac := hmac.New(sha256.New, []byte("twitch-secret"))
	_, _ = mac.Write([]byte(messageID + timestamp))
	_, _ = mac.Write(body)
	err := uc.ReceiveWebhook(context.Background(), domain.PlatformTwitch, map[string][]string{
		"Twitch-Eventsub-Message-Id":        {messageID},
		"Twitch-Eventsub-Message-Timestamp": {timestamp},
		"Twitch-Eventsub-Message-Signature": {"sha256=" + hex.EncodeToString(mac.Sum(nil))},
		"Twitch-Eventsub-Message-Type":      {"webhook_callback_verification"},
	}, body)
	if err != nil {
		t.Fatal(err)
	}
	if bindingRepo.confirmedID != "provider-sub-1" {
		t.Fatalf("confirmed subscription = %q", bindingRepo.confirmedID)
	}
}

func TestPlatformWebhookRejectsUnboundTwitchChatSubscription(t *testing.T) {
	repo := &fakePlatformRepo{}
	bindingRepo := &fakeTwitchEventSubRepository{binding: &domain.LiveCommentBinding{ExternalAccountID: "channel-1"}}
	uc := NewPlatformWebhookUsecaseWithBindings(
		repo, bindingRepo, &fakeCanonicalChatIngestor{},
		config.PlatformWebhookConfig{TwitchEventSubSecret: "twitch-secret"},
		slog.New(slog.NewTextHandler(io.Discard, nil)), fixedClock{},
	)
	body := []byte(`{"subscription":{"id":"attacker-subscription","status":"enabled","type":"channel.chat.message","version":"1","condition":{"broadcaster_user_id":"channel-1"}},"event":{"broadcaster_user_id":"channel-1","message_id":"chat-1","message":{"text":"unbound"}}}`)
	timestamp := fixedClock{}.Now().Add(-time.Minute).Format(time.RFC3339)
	messageID := "eventsub-unbound"
	mac := hmac.New(sha256.New, []byte("twitch-secret"))
	_, _ = mac.Write([]byte(messageID + timestamp))
	_, _ = mac.Write(body)
	err := uc.ReceiveWebhook(context.Background(), domain.PlatformTwitch, map[string][]string{
		"Twitch-Eventsub-Message-Id":        {messageID},
		"Twitch-Eventsub-Message-Timestamp": {timestamp},
		"Twitch-Eventsub-Message-Signature": {"sha256=" + hex.EncodeToString(mac.Sum(nil))},
		"Twitch-Eventsub-Message-Type":      {"notification"},
	}, body)
	if !errors.Is(err, domain.ErrProviderSubscriptionNotFound) {
		t.Fatalf("ReceiveWebhook() error = %v", err)
	}
	if len(repo.events) != 0 {
		t.Fatalf("unbound callback reached durable processing: %+v", repo.events)
	}
}

func newTestPlatformWebhookUsecase(repo domain.PlatformRepository, cfg config.PlatformWebhookConfig) domain.PlatformWebhookUsecase {
	return NewPlatformWebhookUsecase(repo, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), fixedClock{})
}

func facebookSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func tiktokSignature(secret string, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "." + string(body)))
	return "t=" + timestamp + ",s=" + hex.EncodeToString(mac.Sum(nil))
}

type fixedClock struct{}

func (fixedClock) Now() time.Time {
	return time.Date(2026, 6, 18, 0, 0, 0, 0, time.UTC)
}

type fakePlatformRepo struct {
	events             []domain.WebhookEventRecord
	eventKeys          map[string]bool
	tokensByOpenID     map[string]*domain.StoredConnectionTokens
	connection         *domain.PlatformConnection
	connections        []*domain.PlatformConnection
	tokens             *domain.StoredConnectionTokens
	updatedTokens      *domain.StoredConnectionTokens
	updatedStatus      string
	disconnected       bool
	disconnectFailures int
	webhookStates      map[string]*fakeWebhookState
}

type fakeWebhookState struct {
	status     string
	claimToken string
	attempt    int
}

func (r *fakePlatformRepo) SaveTikTokShopAuthorization(context.Context, []domain.AuthorizedShopConnection) ([]domain.PlatformConnection, error) {
	return nil, domain.ErrValidation
}

func (r *fakePlatformRepo) UpsertConnection(ctx context.Context, conn *domain.StoredConnectionTokens, accountName string, metadata map[string]any) (*domain.PlatformConnection, error) {
	return nil, domain.ErrConnectionNotFound
}

func (r *fakePlatformRepo) GetConnection(ctx context.Context, tenantID, connectionID string) (*domain.PlatformConnection, error) {
	if r.connection != nil && r.connection.TenantID == tenantID && r.connection.ID == connectionID {
		return r.connection, nil
	}
	return nil, domain.ErrConnectionNotFound
}

func (r *fakePlatformRepo) GetConnectionByExternalAccount(ctx context.Context, tenantID, platform, externalAccountID string) (*domain.PlatformConnection, error) {
	return nil, domain.ErrConnectionNotFound
}

func (r *fakePlatformRepo) GetConnectionTokens(ctx context.Context, tenantID, connectionID string) (*domain.StoredConnectionTokens, error) {
	if r.tokens != nil && r.tokens.TenantID == tenantID && r.tokens.ConnectionID == connectionID {
		copy := *r.tokens
		return &copy, nil
	}
	return nil, domain.ErrConnectionNotFound
}

func (r *fakePlatformRepo) GetConnectionTokensByOpenID(ctx context.Context, platform, openID string) (*domain.StoredConnectionTokens, error) {
	if r.tokensByOpenID == nil {
		return nil, domain.ErrConnectionNotFound
	}
	tokens, ok := r.tokensByOpenID[openID]
	if !ok {
		return nil, domain.ErrConnectionNotFound
	}
	return tokens, nil
}

func (r *fakePlatformRepo) UpdateConnectionTokens(ctx context.Context, connectionID string, tokens *domain.StoredConnectionTokens, status string) error {
	copy := *tokens
	r.updatedTokens = &copy
	r.updatedStatus = status
	return nil
}

func (r *fakePlatformRepo) MarkConnectionDisconnected(ctx context.Context, tenantID, connectionID string) error {
	if r.disconnectFailures > 0 {
		r.disconnectFailures--
		return errors.New("temporary database failure")
	}
	r.disconnected = true
	return nil
}

func (r *fakePlatformRepo) ListConnections(ctx context.Context, tenantID, platform string) ([]*domain.PlatformConnection, error) {
	if r.connections == nil {
		return nil, nil
	}
	items := make([]*domain.PlatformConnection, 0, len(r.connections))
	for _, connection := range r.connections {
		if connection != nil && connection.TenantID == tenantID && (platform == "" || connection.Platform == platform) {
			items = append(items, connection)
		}
	}
	return items, nil
}

func (r *fakePlatformRepo) ResolveWebhookEventOwnership(ctx context.Context, platform, externalAccountID string) (*domain.WebhookEventOwnership, error) {
	if r.tokensByOpenID == nil {
		return nil, domain.ErrConnectionNotFound
	}
	tokens, ok := r.tokensByOpenID[externalAccountID]
	if !ok {
		return nil, domain.ErrConnectionNotFound
	}
	return &domain.WebhookEventOwnership{TenantID: tokens.TenantID, PlatformConnectionID: tokens.ConnectionID}, nil
}

func (r *fakePlatformRepo) ClaimWebhookEvent(ctx context.Context, event domain.WebhookEventRecord, now, leaseUntil time.Time) (*domain.WebhookEventClaim, error) {
	if r.webhookStates == nil {
		r.webhookStates = make(map[string]*fakeWebhookState)
	}
	key := r.eventKey(event)
	state, exists := r.webhookStates[key]
	if !exists {
		state = &fakeWebhookState{status: domain.WebhookProcessingPending}
		r.webhookStates[key] = state
		r.events = append(r.events, event)
	}
	switch state.status {
	case domain.WebhookProcessingProcessed:
		return nil, domain.ErrWebhookDuplicate
	case domain.WebhookProcessingInProgress:
		return nil, domain.ErrWebhookProcessing
	}
	state.status = domain.WebhookProcessingInProgress
	state.attempt++
	state.claimToken = "claim-" + strconv.Itoa(state.attempt)
	return &domain.WebhookEventClaim{EventID: key, ClaimToken: state.claimToken, Attempt: state.attempt}, nil
}

func (r *fakePlatformRepo) MarkWebhookEventProcessed(ctx context.Context, eventID, claimToken string, processedAt time.Time) error {
	state := r.webhookStates[eventID]
	if state == nil || state.status != domain.WebhookProcessingInProgress || state.claimToken != claimToken {
		return domain.ErrWebhookProcessingClaimLost
	}
	state.status = domain.WebhookProcessingProcessed
	state.claimToken = ""
	return nil
}

func (r *fakePlatformRepo) MarkWebhookEventFailed(ctx context.Context, eventID, claimToken, reason string, failedAt time.Time) error {
	state := r.webhookStates[eventID]
	if state == nil || state.status != domain.WebhookProcessingInProgress || state.claimToken != claimToken {
		return domain.ErrWebhookProcessingClaimLost
	}
	state.status = domain.WebhookProcessingFailed
	state.claimToken = ""
	return nil
}

func (r *fakePlatformRepo) eventKey(event domain.WebhookEventRecord) string {
	return event.Platform + ":" + event.DedupeKey
}

func (r *fakePlatformRepo) CreateTradeOrder(ctx context.Context, order *domain.TradeOrder) error {
	return nil
}

func (r *fakePlatformRepo) GetTradeOrderByInternalID(ctx context.Context, platform, internalOrderID string) (*domain.TradeOrder, error) {
	return nil, domain.ErrOrderNotFound
}

func (r *fakePlatformRepo) GetTradeOrderByTradeOrderID(ctx context.Context, platform, tradeOrderID string) (*domain.TradeOrder, error) {
	return nil, domain.ErrOrderNotFound
}

func (r *fakePlatformRepo) UpdateTradeOrderStatus(ctx context.Context, platform, tradeOrderID, status string, fulfilledAt *time.Time, metadata map[string]any) (*domain.TradeOrder, error) {
	return nil, domain.ErrOrderNotFound
}

func (r *fakePlatformRepo) UpdateTradeOrderByInternalID(ctx context.Context, platform, internalOrderID, status string, tradeOrderID string, fulfilledAt *time.Time, metadata map[string]any) (*domain.TradeOrder, error) {
	return nil, domain.ErrOrderNotFound
}

func (r *fakePlatformRepo) ClaimNextTikTokWebhook(context.Context, time.Time, time.Time, int) (*domain.WebhookReplayClaim, error) {
	return nil, nil
}
func (r *fakePlatformRepo) BindWebhookEventOwner(context.Context, domain.WebhookEventClaim, domain.WebhookEventOwnership) error {
	return nil
}
func (r *fakePlatformRepo) UpdateTikTokTradeOrder(context.Context, *domain.TradeOrder, string, *time.Time, map[string]any) (*domain.TradeOrder, error) {
	return nil, domain.ErrOrderNotFound
}

func (r *fakePlatformRepo) RevokeTikTokAuthorization(ctx context.Context, openID string, _ time.Time) error {
	tokens, err := r.GetConnectionTokensByOpenID(ctx, domain.PlatformTikTok, openID)
	if errors.Is(err, domain.ErrConnectionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return r.MarkConnectionDisconnected(ctx, tokens.TenantID, tokens.ConnectionID)
}

func (r *fakePlatformRepo) GetTikTokWebhookActivity(context.Context, string, string) (*domain.TikTokWebhookActivity, error) {
	return &domain.TikTokWebhookActivity{}, nil
}

func (r *fakePlatformRepo) RegisterOAuthState(context.Context, string, string, string, string, time.Time) error {
	return domain.ErrOAuthStateUnavailable
}
func (r *fakePlatformRepo) ConsumeOAuthState(context.Context, string, string, string, string, time.Time) error {
	return domain.ErrOAuthStateUnavailable
}

func (r *fakePlatformRepo) WithConnectionTokenRefresh(ctx context.Context, tenantID, connectionID string, refresh domain.ConnectionTokenRefresh) (*domain.StoredConnectionTokens, error) {
	tokens, err := r.GetConnectionTokens(ctx, tenantID, connectionID)
	if err != nil {
		return nil, err
	}
	changed, err := refresh(ctx, tokens)
	if err != nil {
		return nil, err
	}
	if changed {
		if err := r.UpdateConnectionTokens(ctx, connectionID, tokens, tokens.Status); err != nil {
			return nil, err
		}
	}
	return tokens, nil
}

func (r *fakePlatformRepo) GetTikTokPublicationRequest(context.Context, string, string, string) (*domain.TikTokPublication, error) {
	return nil, domain.ErrPublicationNotFound
}
func (r *fakePlatformRepo) ReserveTikTokPublication(context.Context, *domain.TikTokPublication) (bool, error) {
	return false, domain.ErrValidation
}
func (r *fakePlatformRepo) FinishTikTokPublication(context.Context, string, string, string, string, string, string) error {
	return domain.ErrPublicationNotFound
}
func (r *fakePlatformRepo) GetTikTokPublicationByPublishID(context.Context, string, string, string) (*domain.TikTokPublication, error) {
	return nil, domain.ErrPublicationNotFound
}
func (r *fakePlatformRepo) ListTikTokPublications(context.Context, string, string, string) (*domain.TikTokPublicationPage, error) {
	return &domain.TikTokPublicationPage{Items: []*domain.TikTokPublication{}}, nil
}
func (r *fakePlatformRepo) UpdateTikTokPublicationStatus(context.Context, string, string, string, domain.TikTokPostStatusResponse, time.Time) error {
	return domain.ErrPublicationNotFound
}

func (r *fakePlatformRepo) GetTikTokPublicationByAccountPublishID(context.Context, string, string) (*domain.TikTokPublication, error) {
	return nil, domain.ErrPublicationNotFound
}
func (r *fakePlatformRepo) ApplyTikTokPublicationWebhook(context.Context, domain.TikTokPublicationWebhook) error {
	return domain.ErrPublicationNotFound
}

func (r *fakePlatformRepo) ClaimTikTokPublicationCheck(context.Context) (*domain.TikTokPublicationCheck, error) {
	return nil, nil
}
func (r *fakePlatformRepo) FinishTikTokPublicationCheck(context.Context, domain.TikTokPublicationCheck, time.Duration) error {
	return nil
}
func (r *fakePlatformRepo) AcquireTikTokStatusRead(context.Context, string) (bool, error) {
	return true, nil
}
