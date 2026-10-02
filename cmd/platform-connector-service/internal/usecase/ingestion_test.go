package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type fakeDeduper struct {
	seen map[string]bool
}

func (d *fakeDeduper) MarkSeen(_ context.Context, key string, _ time.Duration) (bool, error) {
	if d.seen == nil {
		d.seen = make(map[string]bool)
	}
	if d.seen[key] {
		return false, nil
	}
	d.seen[key] = true
	return true, nil
}

func (d *fakeDeduper) Forget(_ context.Context, key string) error {
	delete(d.seen, key)
	return nil
}

type publishedEvent struct {
	topic string
	event eventbus.Event
}

type fakePublisher struct {
	events            []publishedEvent
	err               error
	failuresRemaining int
	onPublish         func()
}

func (p *fakePublisher) Publish(_ context.Context, topic string, event eventbus.Event) error {
	if p.onPublish != nil {
		p.onPublish()
	}
	if p.err != nil {
		if p.failuresRemaining > 0 {
			p.failuresRemaining--
			return p.err
		}
		if p.failuresRemaining < 0 {
			return p.err
		}
	}
	if p.err != nil && p.failuresRemaining == 0 {
		p.err = nil
	}
	if p.err != nil {
		return p.err
	}
	p.events = append(p.events, publishedEvent{topic: topic, event: event})
	return nil
}

type fakeCommentInbox struct {
	record           *domain.CommentInboxRecord
	created          bool
	storeErr         error
	claimErr         error
	claimAvailable   bool
	stored           bool
	markedPublished  bool
	markedFailed     bool
	storeCalls       int
	facebookStored   bool
	facebookFence    domain.FacebookCommentIntakeFence
	facebookStoreErr error
}

func (f *fakeCommentInbox) StoreCanonical(_ context.Context, message domain.NormalizedChatMessage) (*domain.CommentInboxRecord, bool, error) {
	f.storeCalls++
	f.stored = true
	if f.storeErr != nil {
		return nil, false, f.storeErr
	}
	if f.record == nil {
		message.PlatformAccountID = "account-1"
		message.PlatformConnectionID = "connection-1"
		f.record = &domain.CommentInboxRecord{
			ID:               "inbox-1",
			DedupeKey:        "dedupe-1",
			ContentHash:      "content-1",
			RawEventID:       "raw-event-1",
			PublishStatus:    domain.CommentPublishPending,
			CanonicalMessage: message,
		}
		f.created = true
	}
	return f.record, f.created && f.storeCalls == 1, nil
}

func (f *fakeCommentInbox) StoreFacebookCanonical(ctx context.Context, message domain.NormalizedChatMessage, fence domain.FacebookCommentIntakeFence) (*domain.CommentInboxRecord, bool, error) {
	f.facebookStored = true
	f.facebookFence = fence
	if f.facebookStoreErr != nil {
		return nil, false, f.facebookStoreErr
	}
	return f.StoreCanonical(ctx, message)
}

func (f *fakeCommentInbox) ClaimForPublish(_ context.Context, _, _ string, _ time.Time) (string, bool, error) {
	if f.claimErr != nil {
		return "", false, f.claimErr
	}
	if !f.claimAvailable || f.record.PublishStatus == domain.CommentPublishPublished {
		return "", false, nil
	}
	f.record.PublishStatus = domain.CommentPublishPublishing
	return "claim-1", true, nil
}

func (f *fakeCommentInbox) MarkPublished(_ context.Context, _, _, _, _ string, publishedAt time.Time) error {
	f.markedPublished = true
	f.record.PublishStatus = domain.CommentPublishPublished
	f.record.PublishedAt = &publishedAt
	return nil
}

func (f *fakeCommentInbox) MarkPublishFailed(_ context.Context, _, _, _, _ string, _ time.Time) error {
	f.markedFailed = true
	f.record.PublishStatus = domain.CommentPublishFailed
	return nil
}

func TestIngestChatMessagePersistsAndClaimsDurableInboxBeforePublish(t *testing.T) {
	inbox := &fakeCommentInbox{claimAvailable: true}
	publisher := &fakePublisher{}
	publisher.onPublish = func() {
		if !inbox.stored {
			t.Fatal("raw event was published before canonical inbox persistence")
		}
		if inbox.record.PublishStatus != domain.CommentPublishPublishing {
			t.Fatalf("publish status at publish = %q, want publishing", inbox.record.PublishStatus)
		}
	}
	uc := NewIngestionUsecaseWithCommentInbox(&fakeDeduper{}, publisher, inbox, time.Hour, time.Hour)

	result, err := uc.IngestChatMessage(context.Background(), domain.ChatMessageRequest{
		EventID:           "provider-event-1",
		TenantID:          "tenant-1",
		SessionID:         "session-1",
		Platform:          "youtube",
		PlatformMessageID: "comment-1",
		Message:           "Giá sản phẩm bao nhiêu?",
	})
	if err != nil {
		t.Fatalf("IngestChatMessage() error = %v", err)
	}
	if result.Status != "accepted" || result.Duplicate {
		t.Fatalf("result = %#v, want accepted", result)
	}
	if len(publisher.events) != 1 || publisher.events[0].event.EventID != "raw-event-1" {
		t.Fatalf("published events = %#v, want deterministic raw event", publisher.events)
	}
	if !inbox.markedPublished || inbox.markedFailed {
		t.Fatalf("published/failed markers = %v/%v", inbox.markedPublished, inbox.markedFailed)
	}
	payload := publisher.events[0].event.Payload.(domain.NormalizedChatMessage)
	if payload.PlatformAccountID != "account-1" || payload.PlatformConnectionID != "connection-1" {
		t.Fatalf("canonical binding = %q/%q", payload.PlatformAccountID, payload.PlatformConnectionID)
	}
}

func TestNormalizeChatUsesStableUpstreamIdentityAsExternalMessageFallback(t *testing.T) {
	uc := NewIngestionUsecase(&fakeDeduper{}, &fakePublisher{}, time.Hour, time.Hour)

	fromEvent, err := uc.normalizeChat(domain.ChatMessageRequest{
		EventID:   "provider-event-1",
		TenantID:  "tenant-1",
		SessionID: "session-1",
		Message:   "Xin chào",
	})
	if err != nil {
		t.Fatalf("normalizeChat(event id) error = %v", err)
	}
	if fromEvent.PlatformMessageID != "provider-event-1" {
		t.Fatalf("platform message id = %q, want provider event identity", fromEvent.PlatformMessageID)
	}

	fromIdempotency, err := uc.normalizeChat(domain.ChatMessageRequest{
		IdempotencyKey: "webhook-delivery-1",
		TenantID:       "tenant-1",
		SessionID:      "session-1",
		Message:        "Xin chào",
	})
	if err != nil {
		t.Fatalf("normalizeChat(idempotency key) error = %v", err)
	}
	if fromIdempotency.PlatformMessageID != "webhook-delivery-1" {
		t.Fatalf("platform message id = %q, want idempotency identity", fromIdempotency.PlatformMessageID)
	}
}

func TestNormalizeChatRejectsFacebookGraphCommentWithoutValidProviderTime(t *testing.T) {
	uc := NewIngestionUsecase(&fakeDeduper{}, &fakePublisher{}, time.Hour, time.Hour)
	base := domain.ChatMessageRequest{
		TenantID: "tenant-1", SessionID: "session-1", Platform: domain.PlatformFacebook,
		PlatformMessageID: "comment-1", Message: "Xin chào", Metadata: map[string]any{"source": "facebook_graph_api"},
	}
	if _, err := uc.normalizeChat(base); !errors.Is(err, domain.ErrFacebookCommentTimestampMissing) {
		t.Fatalf("missing provider time error = %v", err)
	}
	base.Timestamp = "not-a-timestamp"
	if _, err := uc.normalizeChat(base); !errors.Is(err, domain.ErrFacebookCommentTimestampInvalid) {
		t.Fatalf("invalid provider time error = %v", err)
	}
	base.Timestamp = "2026-09-24T02:00:00+07:00"
	normalized, err := uc.normalizeChat(base)
	if err != nil {
		t.Fatal(err)
	}
	if normalized.ReceivedAt.Format(time.RFC3339Nano) != "2026-09-23T19:00:00Z" || normalized.Metadata["source_timestamp_generated"] != nil {
		t.Fatalf("facebook provider timestamp was changed/generated: %#v", normalized)
	}
}

func TestIngestFacebookChatMessageUsesFencedDurableInboxBeforePublish(t *testing.T) {
	inbox := &fakeCommentInbox{claimAvailable: true}
	publisher := &fakePublisher{}
	uc := NewIngestionUsecaseWithCommentInbox(&fakeDeduper{}, publisher, inbox, time.Hour, time.Hour)
	fence := domain.FacebookCommentIntakeFence{
		BindingID: "binding-1", ClaimToken: "claim-1", TenantID: "tenant-1", SessionID: "session-1",
		PlatformConnectionID: "connection-1", ExternalAccountID: "page-1", ExternalLiveID: "live-1",
	}
	request := domain.ChatMessageRequest{
		EventID: "comment-1", TenantID: "tenant-1", SessionID: "session-1", Platform: domain.PlatformFacebook,
		PlatformConnectionID: "connection-1", PlatformAccountID: "page-1", PlatformMessageID: "comment-1",
		Message: "Xin chào", Timestamp: "2026-09-24T02:00:00Z",
		Metadata: map[string]any{"source": "facebook_graph_api", "facebook_live_video_id": "live-1"},
	}
	if _, err := uc.IngestFacebookChatMessage(context.Background(), request, fence); err != nil {
		t.Fatal(err)
	}
	if !inbox.facebookStored || inbox.facebookFence != fence || len(publisher.events) != 1 {
		t.Fatalf("fenced store/publish = %#v/%#v/%d", inbox.facebookStored, inbox.facebookFence, len(publisher.events))
	}
}

func TestIngestFacebookChatMessageDeduplicatesCursorRestartAndRejectsOverLimitInput(t *testing.T) {
	inbox := &fakeCommentInbox{claimAvailable: true}
	publisher := &fakePublisher{}
	uc := NewIngestionUsecaseWithCommentInbox(&fakeDeduper{}, publisher, inbox, time.Hour, time.Hour)
	fence := domain.FacebookCommentIntakeFence{
		BindingID: "binding-1", ClaimToken: "claim-1", TenantID: "tenant-1", SessionID: "session-1",
		PlatformConnectionID: "connection-1", ExternalAccountID: "page-1", ExternalLiveID: "live-1",
	}
	request := domain.ChatMessageRequest{
		EventID: "comment-1", TenantID: "tenant-1", SessionID: "session-1", Platform: domain.PlatformFacebook,
		PlatformConnectionID: "connection-1", PlatformAccountID: "page-1", PlatformMessageID: "comment-1",
		Message: "Xin chào", Timestamp: "2026-09-24T02:00:00Z",
		Metadata: map[string]any{"source": "facebook_graph_api", "facebook_live_video_id": "live-1"},
	}
	if _, err := uc.IngestFacebookChatMessage(context.Background(), request, fence); err != nil {
		t.Fatal(err)
	}
	result, err := uc.IngestFacebookChatMessage(context.Background(), request, fence)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Duplicate || len(publisher.events) != 1 || inbox.storeCalls != 2 {
		t.Fatalf("cursor restart retry was not durable dedup: %#v events=%d stores=%d", result, len(publisher.events), inbox.storeCalls)
	}

	overLimit := request
	overLimit.PlatformMessageID = "comment-2"
	overLimit.Message = strings.Repeat("x", 1001)
	if _, err := uc.IngestFacebookChatMessage(context.Background(), overLimit, fence); err == nil {
		t.Fatal("over-limit Facebook comment entered canonical intake")
	}
	if inbox.storeCalls != 2 {
		t.Fatalf("over-limit Facebook comment reached durable store: %d", inbox.storeCalls)
	}
}

func TestIngestChatMessageDoesNotRepublishPublishedInboxDuplicate(t *testing.T) {
	inbox := &fakeCommentInbox{
		claimAvailable: true,
		record: &domain.CommentInboxRecord{
			ID:            "inbox-1",
			RawEventID:    "raw-event-1",
			PublishStatus: domain.CommentPublishPublished,
			CanonicalMessage: domain.NormalizedChatMessage{
				TenantID: "tenant-1", SessionID: "session-1", RequestID: "request-1",
			},
		},
	}
	publisher := &fakePublisher{}
	uc := NewIngestionUsecaseWithCommentInbox(&fakeDeduper{}, publisher, inbox, time.Hour, time.Hour)

	result, err := uc.IngestChatMessage(context.Background(), domain.ChatMessageRequest{
		TenantID: "tenant-1", SessionID: "session-1", Message: "Xin chào",
	})
	if err != nil {
		t.Fatalf("IngestChatMessage() error = %v", err)
	}
	if result.Status != "duplicate" || !result.Duplicate {
		t.Fatalf("result = %#v, want published duplicate", result)
	}
	if len(publisher.events) != 0 {
		t.Fatalf("published events = %d, want 0", len(publisher.events))
	}
}

func TestIngestChatMessagePublishFailureRemainsReplayable(t *testing.T) {
	inbox := &fakeCommentInbox{claimAvailable: true}
	publisher := &fakePublisher{err: errors.New("kafka unavailable"), failuresRemaining: -1}
	uc := NewIngestionUsecaseWithCommentInbox(&fakeDeduper{}, publisher, inbox, time.Hour, time.Hour)
	uc.publishBackoffs = nil
	request := domain.ChatMessageRequest{
		TenantID: "tenant-1", SessionID: "session-1", Platform: "facebook",
		PlatformMessageID: "comment-1", Message: "Còn hàng không?",
	}

	if _, err := uc.IngestChatMessage(context.Background(), request); err == nil {
		t.Fatal("first IngestChatMessage() error = nil, want publish failure")
	}
	if !inbox.markedFailed || inbox.record.PublishStatus != domain.CommentPublishFailed {
		t.Fatalf("failed inbox state = %v/%q", inbox.markedFailed, inbox.record.PublishStatus)
	}
	publisher.err = nil
	inbox.markedFailed = false
	result, err := uc.IngestChatMessage(context.Background(), request)
	if err != nil {
		t.Fatalf("replayed IngestChatMessage() error = %v", err)
	}
	if !result.Duplicate || !inbox.markedPublished || len(publisher.events) != 1 {
		t.Fatalf("replay result = %#v, marked=%v events=%d", result, inbox.markedPublished, len(publisher.events))
	}
}

func TestIngestChatMessageNormalizesDedupesAndPublishes(t *testing.T) {
	deduper := &fakeDeduper{}
	publisher := &fakePublisher{}
	uc := NewIngestionUsecase(deduper, publisher, time.Hour, time.Hour)
	uc.now = func() time.Time { return time.Date(2026, 6, 19, 10, 0, 0, 0, time.UTC) }

	result, err := uc.IngestChatMessage(context.Background(), domain.ChatMessageRequest{
		EventID:           "evt-chat-1",
		TenantID:          " tenant-1 ",
		StreamID:          " stream-1 ",
		Platform:          "Facebook",
		PlatformMessageID: "msg-1",
		UserName:          "Huy",
		Message:           "  gia   bao nhieu? ",
	})
	if err != nil {
		t.Fatalf("IngestChatMessage() error = %v", err)
	}

	if result.Status != "accepted" || result.Duplicate {
		t.Fatalf("result = %#v, want accepted non-duplicate", result)
	}
	if len(publisher.events) != 1 {
		t.Fatalf("published events = %d, want 1", len(publisher.events))
	}
	if publisher.events[0].topic != domain.TopicChatMessageReceived {
		t.Fatalf("topic = %q, want %q", publisher.events[0].topic, domain.TopicChatMessageReceived)
	}
	if publisher.events[0].event.EventID != "evt-chat-1" {
		t.Fatalf("event id = %q, want upstream event id", publisher.events[0].event.EventID)
	}

	payload, ok := publisher.events[0].event.Payload.(domain.NormalizedChatMessage)
	if !ok {
		t.Fatalf("payload type = %T, want NormalizedChatMessage", publisher.events[0].event.Payload)
	}
	if payload.TenantID != "tenant-1" || payload.SessionID != "stream-1" {
		t.Fatalf("payload tenant/session = %q/%q", payload.TenantID, payload.SessionID)
	}
	if payload.Platform != "facebook" || payload.NormalizedText != "gia bao nhieu?" {
		t.Fatalf("payload platform/text = %q/%q", payload.Platform, payload.NormalizedText)
	}
}

func TestIngestChatMessageSkipsDuplicate(t *testing.T) {
	deduper := &fakeDeduper{seen: map[string]bool{
		"dedupe:chat:chat:tenant-1:stream-1:api:msg-1": true,
	}}
	publisher := &fakePublisher{}
	uc := NewIngestionUsecase(deduper, publisher, time.Hour, time.Hour)

	result, err := uc.IngestChatMessage(context.Background(), domain.ChatMessageRequest{
		TenantID:          "tenant-1",
		SessionID:         "stream-1",
		Platform:          "api",
		PlatformMessageID: "msg-1",
		Message:           "hello",
	})
	if err != nil {
		t.Fatalf("IngestChatMessage() error = %v", err)
	}
	if result.Status != "duplicate" || !result.Duplicate {
		t.Fatalf("result = %#v, want duplicate", result)
	}
	if len(publisher.events) != 0 {
		t.Fatalf("published events = %d, want 0", len(publisher.events))
	}
}

func TestRequestMediaJobNormalizesAndPublishesScriptAndAIJobEvents(t *testing.T) {
	deduper := &fakeDeduper{}
	publisher := &fakePublisher{}
	uc := NewIngestionUsecase(deduper, publisher, time.Hour, time.Hour)

	result, err := uc.RequestMediaJob(context.Background(), domain.MediaJobRequest{
		RequestID:   "req-1",
		TenantID:    "tenant-1",
		UserID:      "user-1",
		SessionID:   "session-1",
		ScriptID:    "script-1",
		Script:      "  Xin   chao  ",
		Style:       "product-demo",
		DurationMs:  45000,
		OutputTypes: []string{"Video", "audio", "video"},
	})
	if err != nil {
		t.Fatalf("RequestMediaJob() error = %v", err)
	}
	if result.Status != "accepted" || result.Duplicate {
		t.Fatalf("result = %#v, want accepted non-duplicate", result)
	}
	if len(publisher.events) != 2 {
		t.Fatalf("published events = %d, want 2", len(publisher.events))
	}
	if publisher.events[0].topic != domain.TopicScriptReceived {
		t.Fatalf("first topic = %q, want %q", publisher.events[0].topic, domain.TopicScriptReceived)
	}
	if publisher.events[1].topic != domain.TopicAIMediaJobRequested {
		t.Fatalf("second topic = %q, want %q", publisher.events[1].topic, domain.TopicAIMediaJobRequested)
	}

	payload, ok := publisher.events[1].event.Payload.(domain.NormalizedMediaJob)
	if !ok {
		t.Fatalf("payload type = %T, want NormalizedMediaJob", publisher.events[1].event.Payload)
	}
	if payload.Input.Script != "Xin chao" {
		t.Fatalf("script = %q, want normalized script", payload.Input.Script)
	}
	if got := payload.Generation.OutputTypes; len(got) != 2 || got[0] != "video" || got[1] != "audio" {
		t.Fatalf("output types = %#v, want deduplicated lowercase values", got)
	}
}

func TestRequestMediaJobValidatesRequiredPayload(t *testing.T) {
	uc := NewIngestionUsecase(&fakeDeduper{}, &fakePublisher{}, time.Hour, time.Hour)

	_, err := uc.RequestMediaJob(context.Background(), domain.MediaJobRequest{
		TenantID:  "tenant-1",
		UserID:    "user-1",
		SessionID: "session-1",
	})
	if err == nil {
		t.Fatal("RequestMediaJob() error = nil, want validation error")
	}
	if !IsValidationError(err) {
		t.Fatalf("error = %v, want validation error", err)
	}
}

func TestPublisherTransientFailureIsRetried(t *testing.T) {
	deduper := &fakeDeduper{}
	publisher := &fakePublisher{err: errors.New("leader not available"), failuresRemaining: 1}
	uc := NewIngestionUsecase(deduper, publisher, time.Hour, time.Hour)
	uc.publishBackoffs = []time.Duration{0}

	result, err := uc.IngestChatMessage(context.Background(), domain.ChatMessageRequest{
		TenantID:          "tenant-1",
		SessionID:         "session-1",
		PlatformMessageID: "msg-1",
		Message:           "hello",
	})
	if err != nil {
		t.Fatalf("IngestChatMessage() error = %v", err)
	}
	if result.Status != "accepted" {
		t.Fatalf("status = %q, want accepted", result.Status)
	}
	if len(publisher.events) != 1 {
		t.Fatalf("published events = %d, want 1", len(publisher.events))
	}
}

func TestPublisherFailureReleasesDedupeKey(t *testing.T) {
	deduper := &fakeDeduper{}
	uc := NewIngestionUsecase(deduper, &fakePublisher{err: errors.New("kafka down"), failuresRemaining: -1}, time.Hour, time.Hour)
	uc.publishBackoffs = nil

	_, err := uc.IngestChatMessage(context.Background(), domain.ChatMessageRequest{
		TenantID:          "tenant-1",
		SessionID:         "session-1",
		PlatformMessageID: "msg-1",
		Message:           "hello",
	})
	if err == nil {
		t.Fatal("IngestChatMessage() error = nil, want publish error")
	}
	if deduper.seen["dedupe:chat:chat:tenant-1:session-1:api:msg-1"] {
		t.Fatal("dedupe key should be released after publish failure")
	}
}
