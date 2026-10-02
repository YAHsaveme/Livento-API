package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

// facebookOverLimitMessage is the canonical text-limit violation message.
const facebookOverLimitMessage = "comment text must be valid UTF-8 and contain at most 1000 Unicode code points"

type ValidationError struct {
	Message string
	Cause   error
}

func (e *ValidationError) Error() string {
	return e.Message
}

func (e *ValidationError) Unwrap() error {
	return e.Cause
}

func IsValidationError(err error) bool {
	var validationErr *ValidationError
	return errors.As(err, &validationErr)
}

type Deduper interface {
	MarkSeen(ctx context.Context, key string, ttl time.Duration) (bool, error)
	Forget(ctx context.Context, key string) error
}

type Publisher interface {
	Publish(ctx context.Context, topic string, event eventbus.Event) error
}

type canonicalCommentStore func(context.Context, domain.NormalizedChatMessage) (*domain.CommentInboxRecord, bool, error)

type IngestionUsecase struct {
	deduper         Deduper
	publisher       Publisher
	commentInbox    domain.CommentInboxRepository
	chatTTL         time.Duration
	mediaJobTTL     time.Duration
	publishLease    time.Duration
	publishBackoffs []time.Duration
	now             func() time.Time
}

func NewIngestionUsecase(deduper Deduper, publisher Publisher, chatTTL, mediaJobTTL time.Duration) *IngestionUsecase {
	return NewIngestionUsecaseWithCommentInbox(deduper, publisher, nil, chatTTL, mediaJobTTL)
}

func NewIngestionUsecaseWithCommentInbox(
	deduper Deduper,
	publisher Publisher,
	commentInbox domain.CommentInboxRepository,
	chatTTL,
	mediaJobTTL time.Duration,
) *IngestionUsecase {
	return &IngestionUsecase{
		deduper:         deduper,
		publisher:       publisher,
		commentInbox:    commentInbox,
		chatTTL:         chatTTL,
		mediaJobTTL:     mediaJobTTL,
		publishLease:    time.Minute,
		publishBackoffs: []time.Duration{100 * time.Millisecond, 250 * time.Millisecond},
		now:             func() time.Time { return time.Now().UTC() },
	}
}

func (u *IngestionUsecase) IngestChatMessage(ctx context.Context, req domain.ChatMessageRequest) (*domain.IngestionResult, error) {
	normalized, err := u.normalizeChat(req)
	if err != nil {
		return nil, err
	}
	if u.commentInbox != nil {
		return u.ingestDurableChatMessage(ctx, normalized)
	}

	dedupeKey := dedupeKey("chat", normalized.IdempotencyKey)
	firstSeen, err := u.deduper.MarkSeen(ctx, dedupeKey, u.chatTTL)
	if err != nil {
		return nil, fmt.Errorf("dedupe chat message: %w", err)
	}
	if !firstSeen {
		return &domain.IngestionResult{
			Status:     "duplicate",
			Duplicate:  true,
			RequestID:  normalized.RequestID,
			EventID:    normalized.EventID,
			Topics:     []string{domain.TopicChatMessageReceived},
			Normalized: normalized,
		}, nil
	}

	event := eventbus.NewEvent(domain.TopicChatMessageReceived, domain.EventVersion, normalized.TenantID, normalized)
	if normalized.EventID != "" {
		event.EventID = normalized.EventID
	}
	event.SessionID = normalized.SessionID
	event.CorrelationID = normalized.CorrelationID

	if err := u.publishWithRetry(ctx, domain.TopicChatMessageReceived, event); err != nil {
		_ = u.deduper.Forget(ctx, dedupeKey)
		return nil, fmt.Errorf("publish chat message: %w", err)
	}

	return &domain.IngestionResult{
		Status:     "accepted",
		RequestID:  normalized.RequestID,
		EventID:    event.EventID,
		Topics:     []string{domain.TopicChatMessageReceived},
		Normalized: normalized,
	}, nil
}

// IngestFacebookChatMessage is the Graph collector's only canonical intake
// path. The repository transaction verifies the live-binding lease immediately
// before the inbox write, so an expired or rebound worker cannot persist a
// stale comment and later rely on durable deduplication to hide the race.
func (u *IngestionUsecase) IngestFacebookChatMessage(
	ctx context.Context,
	req domain.ChatMessageRequest,
	fence domain.FacebookCommentIntakeFence,
) (*domain.IngestionResult, error) {
	normalized, err := u.normalizeChat(req)
	if err != nil {
		return nil, err
	}
	if u.commentInbox == nil {
		return nil, errors.New("facebook canonical intake requires a durable inbox")
	}
	inbox, ok := u.commentInbox.(domain.FacebookCommentInboxRepository)
	if !ok {
		return nil, errors.New("facebook canonical intake requires a fenced durable inbox")
	}
	return u.ingestDurableStoredChatMessage(ctx, normalized, func(ctx context.Context, message domain.NormalizedChatMessage) (*domain.CommentInboxRecord, bool, error) {
		return inbox.StoreFacebookCanonical(ctx, message, fence)
	})
}

func (u *IngestionUsecase) ingestDurableChatMessage(ctx context.Context, normalized domain.NormalizedChatMessage) (*domain.IngestionResult, error) {
	return u.ingestDurableStoredChatMessage(ctx, normalized, u.commentInbox.StoreCanonical)
}

func (u *IngestionUsecase) ingestDurableStoredChatMessage(
	ctx context.Context,
	normalized domain.NormalizedChatMessage,
	store canonicalCommentStore,
) (*domain.IngestionResult, error) {
	record, created, err := store(ctx, normalized)
	if err != nil {
		if errors.Is(err, domain.ErrCommentSessionNotFound) ||
			errors.Is(err, domain.ErrCommentBindingMismatch) ||
			errors.Is(err, domain.ErrCommentIdempotencyConflict) {
			return nil, &ValidationError{Message: err.Error(), Cause: err}
		}
		return nil, fmt.Errorf("store canonical comment inbox: %w", err)
	}
	if record == nil {
		return nil, errors.New("store canonical comment inbox returned no record")
	}
	if record.PublishStatus == domain.CommentPublishPublished {
		return durableCommentResult(record, "duplicate", true), nil
	}

	now := u.now()
	claimToken, claimed, err := u.commentInbox.ClaimForPublish(ctx, record.CanonicalMessage.TenantID, record.ID, now.Add(u.publishLease))
	if err != nil {
		return nil, fmt.Errorf("claim canonical comment for publish: %w", err)
	}
	if !claimed {
		return durableCommentResult(record, "duplicate", true), nil
	}

	event := canonicalCommentEvent(record.CanonicalMessage.TenantID, record)
	if err := u.publishWithRetry(ctx, domain.TopicChatMessageReceived, event); err != nil {
		failureCtx, cancelFailure := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancelFailure()
		markErr := u.commentInbox.MarkPublishFailed(
			failureCtx,
			record.CanonicalMessage.TenantID,
			record.ID,
			claimToken,
			err.Error(),
			u.now(),
		)
		if markErr != nil {
			return nil, errors.Join(fmt.Errorf("publish chat message: %w", err), fmt.Errorf("record publish failure: %w", markErr))
		}
		return nil, fmt.Errorf("publish chat message: %w", err)
	}
	publishStateCtx, cancelPublishState := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancelPublishState()
	if err := u.commentInbox.MarkPublished(
		publishStateCtx,
		record.CanonicalMessage.TenantID,
		record.ID,
		claimToken,
		event.EventID,
		u.now(),
	); err != nil {
		return nil, fmt.Errorf("mark canonical comment published: %w", err)
	}

	status := "accepted"
	return durableCommentResult(record, status, !created), nil
}

func durableCommentResult(record *domain.CommentInboxRecord, status string, duplicate bool) *domain.IngestionResult {
	return &domain.IngestionResult{
		Status:     status,
		Duplicate:  duplicate,
		RequestID:  record.CanonicalMessage.RequestID,
		EventID:    record.RawEventID,
		Topics:     []string{domain.TopicChatMessageReceived},
		Normalized: record.CanonicalMessage,
	}
}

func (u *IngestionUsecase) RequestMediaJob(ctx context.Context, req domain.MediaJobRequest) (*domain.IngestionResult, error) {
	normalized, err := u.normalizeMediaJob(req)
	if err != nil {
		return nil, err
	}

	dedupeKey := dedupeKey("media_job", normalized.IdempotencyKey)
	firstSeen, err := u.deduper.MarkSeen(ctx, dedupeKey, u.mediaJobTTL)
	if err != nil {
		return nil, fmt.Errorf("dedupe media job: %w", err)
	}
	if !firstSeen {
		return &domain.IngestionResult{
			Status:     "duplicate",
			Duplicate:  true,
			RequestID:  normalized.RequestID,
			Topics:     []string{domain.TopicScriptReceived, domain.TopicAIMediaJobRequested},
			Normalized: normalized,
		}, nil
	}

	scriptEvent := eventbus.NewEvent(domain.TopicScriptReceived, domain.EventVersion, normalized.TenantID, normalized)
	scriptEvent.SessionID = normalized.SessionID
	scriptEvent.CorrelationID = normalized.CorrelationID

	if err := u.publishWithRetry(ctx, domain.TopicScriptReceived, scriptEvent); err != nil {
		_ = u.deduper.Forget(ctx, dedupeKey)
		return nil, fmt.Errorf("publish script received: %w", err)
	}

	mediaEvent := eventbus.NewEvent(domain.TopicAIMediaJobRequested, domain.EventVersion, normalized.TenantID, normalized)
	mediaEvent.SessionID = normalized.SessionID
	mediaEvent.CorrelationID = normalized.CorrelationID

	if err := u.publishWithRetry(ctx, domain.TopicAIMediaJobRequested, mediaEvent); err != nil {
		_ = u.deduper.Forget(ctx, dedupeKey)
		return nil, fmt.Errorf("publish ai media job request: %w", err)
	}

	return &domain.IngestionResult{
		Status:     "accepted",
		RequestID:  normalized.RequestID,
		EventID:    mediaEvent.EventID,
		Topics:     []string{domain.TopicScriptReceived, domain.TopicAIMediaJobRequested},
		Normalized: normalized,
	}, nil
}

func (u *IngestionUsecase) normalizeChat(req domain.ChatMessageRequest) (domain.NormalizedChatMessage, error) {
	tenantID := strings.TrimSpace(req.TenantID)
	sessionID := firstNonEmpty(req.SessionID, req.StreamID)
	platform := strings.ToLower(firstNonEmpty(req.Platform, "api"))
	message := req.Message
	if message == "" {
		message = req.Text
	}

	if tenantID == "" {
		return domain.NormalizedChatMessage{}, &ValidationError{Message: "tenant_id is required"}
	}
	if sessionID == "" {
		return domain.NormalizedChatMessage{}, &ValidationError{Message: "session_id or stream_id is required"}
	}
	if strings.TrimSpace(message) == "" {
		return domain.NormalizedChatMessage{}, &ValidationError{Message: "message or text is required"}
	}
	if !utf8.ValidString(message) || utf8.RuneCountInString(message) > 1000 {
		return domain.NormalizedChatMessage{}, &ValidationError{Message: facebookOverLimitMessage}
	}

	facebookGraphComment := platform == domain.PlatformFacebook && metadataString(req.Metadata, "source") == "facebook_graph_api"
	var receivedAt time.Time
	if facebookGraphComment {
		rawTimestamp := strings.TrimSpace(req.Timestamp)
		if rawTimestamp == "" {
			return domain.NormalizedChatMessage{}, &ValidationError{Message: domain.ErrFacebookCommentTimestampMissing.Error(), Cause: domain.ErrFacebookCommentTimestampMissing}
		}
		parsed, err := time.Parse(time.RFC3339Nano, rawTimestamp)
		if err != nil {
			return domain.NormalizedChatMessage{}, &ValidationError{Message: domain.ErrFacebookCommentTimestampInvalid.Error(), Cause: domain.ErrFacebookCommentTimestampInvalid}
		}
		receivedAt = parsed.UTC()
	} else {
		receivedAt = u.parseTimestamp(req.Timestamp)
	}
	metadata := make(map[string]any, len(req.Metadata)+2)
	for key, value := range req.Metadata {
		metadata[key] = value
	}
	if !facebookGraphComment {
		if _, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(req.Timestamp)); err != nil {
			metadata["source_timestamp_generated"] = true
		}
	}
	platformMessageID := firstNonEmpty(req.PlatformMessageID, req.MessageID, req.EventID, req.IdempotencyKey)
	if firstNonEmpty(req.PlatformMessageID, req.MessageID, req.EventID) == "" {
		metadata["source_message_id_generated"] = true
	}
	if platformMessageID == "" {
		platformMessageID = "msg_" + shortHash(tenantID, sessionID, platform, req.UserID, message, receivedAt.Format(time.RFC3339Nano))
	}

	idempotencyKey := firstNonEmpty(req.IdempotencyKey, req.EventID)
	if idempotencyKey == "" {
		idempotencyKey = strings.Join([]string{"chat", tenantID, sessionID, platform, platformMessageID}, ":")
	}

	return domain.NormalizedChatMessage{
		EventID:              strings.TrimSpace(req.EventID),
		RequestID:            firstNonEmpty(req.RequestID, "req_"+shortHash(idempotencyKey)),
		CorrelationID:        strings.TrimSpace(req.CorrelationID),
		IdempotencyKey:       idempotencyKey,
		TenantID:             tenantID,
		SessionID:            sessionID,
		StreamID:             sessionID,
		Platform:             platform,
		Source:               firstNonEmpty(metadataString(req.Metadata, "source"), platform),
		PlatformConnectionID: firstNonEmpty(req.PlatformConnectionID, metadataString(req.Metadata, "platform_connection_id", "connection_id")),
		PlatformAccountID:    firstNonEmpty(req.PlatformAccountID, metadataString(req.Metadata, "platform_account_id", "external_account_id")),
		PlatformMessageID:    platformMessageID,
		MessageID:            platformMessageID,
		UserID:               strings.TrimSpace(req.UserID),
		UserName:             strings.TrimSpace(req.UserName),
		Message:              message,
		NormalizedText:       normalizeText(message),
		Language:             strings.TrimSpace(req.Language),
		ReceivedAt:           receivedAt,
		Metadata:             metadata,
	}, nil
}

func (u *IngestionUsecase) normalizeMediaJob(req domain.MediaJobRequest) (domain.NormalizedMediaJob, error) {
	tenantID := strings.TrimSpace(req.TenantID)
	userID := strings.TrimSpace(req.UserID)
	sessionID := firstNonEmpty(req.SessionID, req.StreamID)
	script := normalizeText(req.Script)

	if tenantID == "" {
		return domain.NormalizedMediaJob{}, &ValidationError{Message: "tenant_id is required"}
	}
	if userID == "" {
		return domain.NormalizedMediaJob{}, &ValidationError{Message: "user_id is required"}
	}
	if sessionID == "" {
		return domain.NormalizedMediaJob{}, &ValidationError{Message: "session_id or stream_id is required"}
	}
	if script == "" {
		return domain.NormalizedMediaJob{}, &ValidationError{Message: "script is required"}
	}
	if req.DurationMs < 0 {
		return domain.NormalizedMediaJob{}, &ValidationError{Message: "duration_ms must be greater than or equal to zero"}
	}

	outputTypes := normalizeOutputTypes(req.OutputTypes)
	style := firstNonEmpty(req.Style, "default")
	language := firstNonEmpty(req.Language, "vi")
	scriptID := firstNonEmpty(req.ScriptID, "script_"+shortHash(tenantID, sessionID, script))
	idempotencyKey := firstNonEmpty(req.IdempotencyKey, req.RequestID)
	if idempotencyKey == "" {
		idempotencyKey = strings.Join([]string{"media_job", tenantID, sessionID, userID, scriptID, shortHash(script, style, strings.Join(outputTypes, ","))}, ":")
	}
	requestID := firstNonEmpty(req.RequestID, "req_"+uuid.NewString())

	return domain.NormalizedMediaJob{
		RequestID:      requestID,
		CorrelationID:  strings.TrimSpace(req.CorrelationID),
		IdempotencyKey: idempotencyKey,
		TenantID:       tenantID,
		UserID:         userID,
		SessionID:      sessionID,
		StreamID:       sessionID,
		ScriptID:       scriptID,
		Input: domain.MediaJobInput{
			Type:     "script",
			Language: language,
			Script:   script,
		},
		Generation: domain.MediaGenerationConfig{
			Style:       style,
			DurationMs:  req.DurationMs,
			OutputTypes: outputTypes,
		},
		Metadata: req.Metadata,
	}, nil
}

func (u *IngestionUsecase) parseTimestamp(raw string) time.Time {
	if raw == "" {
		return u.now()
	}
	parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
	if err != nil {
		return u.now()
	}
	return parsed.UTC()
}

func (u *IngestionUsecase) publishWithRetry(ctx context.Context, topic string, event eventbus.Event) error {
	var err error
	for attempt := 0; attempt <= len(u.publishBackoffs); attempt++ {
		err = u.publisher.Publish(ctx, topic, event)
		if err == nil {
			return nil
		}
		if attempt == len(u.publishBackoffs) {
			break
		}

		timer := time.NewTimer(u.publishBackoffs[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return err
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func normalizeText(value string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
}

func normalizeOutputTypes(values []string) []string {
	if len(values) == 0 {
		return []string{"audio", "video", "thumbnail"}
	}

	seen := make(map[string]struct{}, len(values))
	output := make([]string, 0, len(values))
	for _, value := range values {
		normalized := strings.ToLower(strings.TrimSpace(value))
		if normalized == "" {
			continue
		}
		if _, exists := seen[normalized]; exists {
			continue
		}
		seen[normalized] = struct{}{}
		output = append(output, normalized)
	}
	if len(output) == 0 {
		return []string{"audio", "video", "thumbnail"}
	}
	return output
}

func dedupeKey(scope, key string) string {
	return "dedupe:" + scope + ":" + key
}

func shortHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:16]
}

func metadataString(metadata map[string]any, keys ...string) string {
	for _, key := range keys {
		value, ok := metadata[key]
		if !ok {
			continue
		}
		if text, ok := value.(string); ok {
			if text = strings.TrimSpace(text); text != "" {
				return text
			}
		}
	}
	return ""
}
