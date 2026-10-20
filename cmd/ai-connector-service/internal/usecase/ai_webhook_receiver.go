package usecase

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type AIWebhookEventPublisher interface {
	Publish(ctx context.Context, topic string, event eventbus.Event) error
}

type AIWebhookReceiverOptions struct {
	Secret             string
	RequireSignature   bool
	TimestampTolerance time.Duration
	LockTTL            time.Duration
	ProcessingTimeout  time.Duration
	Clock              func() time.Time
	// Costs stores ai.cost.reported events. nil (the default, flag off) leaves such events exactly as before the
	// feature: recorded in webhook_events and ai_responses, nothing else.
	Costs domain.SessionCostStore
}

type AIWebhookReceiver struct {
	processor domain.GenerationJobUsecase
	store     domain.AIWebhookRepository
	publisher AIWebhookEventPublisher
	logger    *slog.Logger
	opts      AIWebhookReceiverOptions
}

func NewAIWebhookReceiver(
	processor domain.GenerationJobUsecase,
	store domain.AIWebhookRepository,
	publisher AIWebhookEventPublisher,
	logger *slog.Logger,
	opts AIWebhookReceiverOptions,
) *AIWebhookReceiver {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.TimestampTolerance <= 0 {
		opts.TimestampTolerance = 5 * time.Minute
	}
	if opts.LockTTL <= 0 {
		opts.LockTTL = 2 * time.Minute
	}
	if opts.ProcessingTimeout <= 0 {
		opts.ProcessingTimeout = 30 * time.Second
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	if publisher == nil {
		publisher = NewNoopAIWebhookEventPublisher(logger)
	}
	return &AIWebhookReceiver{
		processor: processor,
		store:     store,
		publisher: publisher,
		logger:    logger,
		opts:      opts,
	}
}

func (r *AIWebhookReceiver) Accept(ctx context.Context, input domain.AIWebhookAcceptInput) (*domain.AIWebhookReceiveResult, error) {
	if len(input.Body) == 0 {
		return nil, fmt.Errorf("%w: empty body", domain.ErrAIWebhookInvalid)
	}

	signatureValid := input.SignatureVerified
	if !signatureValid {
		var err error
		signatureValid, err = r.verifySignature(input)
		if err != nil {
			return nil, err
		}
	}

	var rawEnvelope map[string]any
	if err := json.Unmarshal(input.Body, &rawEnvelope); err != nil {
		return nil, fmt.Errorf("%w: invalid json: %v", domain.ErrAIWebhookInvalid, err)
	}

	// Strict cost validation only when ingest is on; flag off keeps the event on the old path (recorded, nothing else).
	if r.opts.Costs != nil && rawEnvelope["event_type"] == domain.AIEventCostReported {
		if err := checkCostBody(input.Body, rawEnvelope); err != nil {
			return nil, err
		}
	}

	var event domain.AIWebhookEvent
	if err := json.Unmarshal(input.Body, &event); err != nil {
		return nil, fmt.Errorf("%w: invalid event envelope: %v", domain.ErrAIWebhookInvalid, err)
	}
	normalizeAIWebhookEvent(&event, input, r.opts.Clock())
	if err := validateAIWebhookEvent(event, input.EventIDHeader); err != nil {
		return nil, err
	}

	payloadHash := sha256.Sum256(input.Body)
	now := r.opts.Clock()
	record := &domain.AIWebhookRecord{
		Source:          domain.AIWebhookSourceRuntime,
		EventID:         event.EventID,
		EventType:       event.EventType,
		EventVersion:    event.EventVersion,
		TenantID:        event.TenantID,
		StreamID:        event.StreamID,
		AISessionID:     event.AISessionID,
		AIJobID:         event.AIJobID,
		RequestID:       event.RequestID,
		SignatureValid:  signatureValid,
		SignatureHeader: strings.TrimSpace(input.SignatureHeader),
		TimestampHeader: strings.TrimSpace(input.TimestampHeader),
		PayloadHash:     hex.EncodeToString(payloadHash[:]),
		RawPayload:      rawEnvelope,
		Status:          domain.AIWebhookStatusProcessing,
		AttemptCount:    1,
		ReceivedAt:      now,
	}

	if r.store == nil {
		return &domain.AIWebhookReceiveResult{
			Status:    "accepted",
			EventID:   event.EventID,
			EventType: event.EventType,
			TenantID:  event.TenantID,
			Acquired:  true,
			Event:     event,
		}, nil
	}

	claim, err := r.store.ClaimWebhookEvent(ctx, record, now.Add(r.opts.LockTTL))
	if err != nil {
		return nil, fmt.Errorf("claim ai webhook event: %w", err)
	}
	if claim.Conflict {
		return &domain.AIWebhookReceiveResult{
			Status:    "conflict",
			Reason:    "payload_hash_mismatch",
			EventID:   event.EventID,
			EventType: event.EventType,
			TenantID:  event.TenantID,
			Duplicate: true,
			Event:     event,
		}, fmt.Errorf("%w: event_id reused with different payload", domain.ErrAIWebhookConflict)
	}
	if !claim.Acquired {
		reason := "duplicate"
		if claim.Record != nil && claim.Record.Status == domain.AIWebhookStatusProcessing {
			reason = "already_processing"
		}
		return &domain.AIWebhookReceiveResult{
			Status:    "duplicate",
			Reason:    reason,
			EventID:   event.EventID,
			EventType: event.EventType,
			TenantID:  event.TenantID,
			Duplicate: true,
			Event:     event,
		}, nil
	}

	return &domain.AIWebhookReceiveResult{
		Status:    "accepted",
		EventID:   event.EventID,
		EventType: event.EventType,
		TenantID:  event.TenantID,
		Acquired:  true,
		Event:     event,
	}, nil
}

func (r *AIWebhookReceiver) Process(ctx context.Context, event domain.AIWebhookEvent) error {
	if r.opts.ProcessingTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.opts.ProcessingTimeout)
		defer cancel()
	}

	err := r.process(ctx, event)
	now := r.opts.Clock()
	if err != nil {
		if r.store != nil {
			markCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			markErr := r.store.MarkWebhookEventFailed(markCtx, domain.AIWebhookSourceRuntime, event.EventID, err.Error(), now)
			if markErr != nil {
				r.logger.Error("failed to mark AI webhook as failed",
					"event_id", event.EventID,
					"error", markErr,
				)
			}
		}
		return err
	}

	if r.store != nil {
		markCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := r.store.MarkWebhookEventProcessed(markCtx, domain.AIWebhookSourceRuntime, event.EventID, now); err != nil {
			return err
		}
	}
	return nil
}

func (r *AIWebhookReceiver) process(ctx context.Context, event domain.AIWebhookEvent) error {
	responseRecord := &domain.AIResponseRecord{
		TenantID:    event.TenantID,
		RequestID:   event.RequestID,
		AIJobID:     event.AIJobID,
		AISessionID: event.AISessionID,
		StreamID:    event.StreamID,
		EventID:     event.EventID,
		EventType:   event.EventType,
		Payload:     cloneMap(event.Payload),
		ReceivedAt:  eventTimestamp(event, r.opts.Clock),
	}

	if r.store != nil {
		if err := r.store.StoreAIResponse(ctx, responseRecord); err != nil {
			return err
		}
		if isAIResponseEvent(event.EventType) {
			if err := r.store.ApplyAIResponseToRequest(ctx, responseRecord); err != nil {
				return err
			}
		}
	}

	if shouldProcessGenerationWebhook(event.EventType) {
		if r.processor == nil {
			return fmt.Errorf("generation webhook processor is not configured")
		}
		if err := r.processor.HandleAIWebhookEvent(ctx, event); err != nil {
			return err
		}
	}

	if event.EventType == domain.AIEventCostReported {
		if err := r.ingestCost(ctx, event); err != nil {
			return err
		}
	}

	if err := r.publishWebhookEvent(ctx, event); err != nil {
		return err
	}

	r.logger.Info("AI webhook processed",
		"event_id", event.EventID,
		"event_type", event.EventType,
		"tenant_id", event.TenantID,
		"request_id", event.RequestID,
	)
	return nil
}

// ingestCost never publishes: topicForAIWebhookEvent returns "" for ai.cost.reported, and nothing here may change that.
func (r *AIWebhookReceiver) ingestCost(ctx context.Context, event domain.AIWebhookEvent) error {
	if r.opts.Costs == nil {
		return nil
	}
	cost, err := ParseSessionCostEvent(event)
	if err == nil {
		var outcome domain.SessionCostOutcome
		outcome, err = r.opts.Costs.IngestSessionCost(ctx, cost)
		if err == nil {
			r.logger.Info("session cost event", "event_id", event.EventID, "tenant_id", event.TenantID, "outcome", outcome)
			return nil
		}
	}
	if errors.Is(err, domain.ErrSessionCostRejected) {
		// Permanent: retrying cannot make a wrong identity right. Processed, logged, never a 5xx loop.
		r.logger.Warn("session cost event rejected", "event_id", event.EventID, "tenant_id", event.TenantID, "reason", err.Error())
		return nil
	}
	return err
}

func (r *AIWebhookReceiver) verifySignature(input domain.AIWebhookAcceptInput) (bool, error) {
	secret := strings.TrimSpace(r.opts.Secret)
	if secret == "" {
		if r.opts.RequireSignature {
			return false, fmt.Errorf("%w: AI_WEBHOOK_SECRET is required", domain.ErrAIWebhookUnauthorized)
		}
		return true, nil
	}

	timestamp := strings.TrimSpace(input.TimestampHeader)
	if timestamp == "" {
		return false, fmt.Errorf("%w: missing X-AI-Timestamp", domain.ErrAIWebhookUnauthorized)
	}
	signedAt, err := parseAIWebhookTimestamp(timestamp)
	if err != nil {
		return false, fmt.Errorf("%w: invalid X-AI-Timestamp: %v", domain.ErrAIWebhookUnauthorized, err)
	}
	now := r.opts.Clock()
	if tolerance := r.opts.TimestampTolerance; tolerance > 0 {
		if signedAt.Before(now.Add(-tolerance)) || signedAt.After(now.Add(tolerance)) {
			return false, fmt.Errorf("%w: X-AI-Timestamp outside tolerance", domain.ErrAIWebhookUnauthorized)
		}
	}

	signature := normalizeHMACSignature(input.SignatureHeader)
	if signature == "" {
		return false, fmt.Errorf("%w: missing X-AI-Signature", domain.ErrAIWebhookUnauthorized)
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(input.Body)
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(signature)) {
		return false, fmt.Errorf("%w: invalid X-AI-Signature", domain.ErrAIWebhookUnauthorized)
	}
	return true, nil
}

func (r *AIWebhookReceiver) publishWebhookEvent(ctx context.Context, event domain.AIWebhookEvent) error {
	topic := topicForAIWebhookEvent(event.EventType)
	if topic == "" || r.publisher == nil {
		return nil
	}

	occurredAt := eventTimestamp(event, r.opts.Clock)
	busEvent := eventbus.Event{
		EventID:       event.EventID,
		EventType:     topic,
		EventVersion:  firstNonEmpty(event.EventVersion, "1.0"),
		TenantID:      event.TenantID,
		SessionID:     firstNonEmpty(event.StreamID, event.AISessionID),
		CorrelationID: event.RequestID,
		OccurredAt:    occurredAt,
		Payload: map[string]any{
			"ai_event_type": event.EventType,
			"request_id":    event.RequestID,
			"ai_job_id":     event.AIJobID,
			"ai_session_id": event.AISessionID,
			"stream_id":     event.StreamID,
			"payload":       cloneMap(event.Payload),
		},
	}
	if err := r.publisher.Publish(ctx, topic, busEvent); err != nil {
		return fmt.Errorf("publish AI webhook event %s: %w", topic, err)
	}
	return nil
}

type noopAIWebhookEventPublisher struct {
	logger *slog.Logger
}

func NewNoopAIWebhookEventPublisher(logger *slog.Logger) AIWebhookEventPublisher {
	if logger == nil {
		logger = slog.Default()
	}
	return &noopAIWebhookEventPublisher{logger: logger}
}

func (p *noopAIWebhookEventPublisher) Publish(_ context.Context, topic string, event eventbus.Event) error {
	p.logger.Debug("noop AI webhook publisher skipped event",
		"topic", topic,
		"event_id", event.EventID,
	)
	return nil
}

func normalizeAIWebhookEvent(event *domain.AIWebhookEvent, input domain.AIWebhookAcceptInput, now time.Time) {
	event.EventID = firstNonEmpty(event.EventID, strings.TrimSpace(input.EventIDHeader))
	event.EventType = strings.TrimSpace(event.EventType)
	event.EventVersion = firstNonEmpty(event.EventVersion, "1.0")
	event.TenantID = strings.TrimSpace(event.TenantID)
	event.StreamID = strings.TrimSpace(event.StreamID)
	event.AISessionID = strings.TrimSpace(event.AISessionID)
	event.AIJobID = strings.TrimSpace(event.AIJobID)
	event.RequestID = strings.TrimSpace(event.RequestID)
	if event.Timestamp.IsZero() {
		if parsed, err := parseAIWebhookTimestamp(strings.TrimSpace(input.TimestampHeader)); err == nil {
			event.Timestamp = parsed.UTC()
		} else {
			event.Timestamp = now.UTC()
		}
	}
	if event.Payload == nil {
		event.Payload = map[string]any{}
	}
}

func validateAIWebhookEvent(event domain.AIWebhookEvent, eventIDHeader string) error {
	if strings.TrimSpace(event.EventID) == "" {
		return fmt.Errorf("%w: event_id is required", domain.ErrAIWebhookInvalid)
	}
	if headerID := strings.TrimSpace(eventIDHeader); headerID != "" && headerID != event.EventID {
		return fmt.Errorf("%w: X-AI-Event-Id does not match body event_id", domain.ErrAIWebhookInvalid)
	}
	if event.EventType == "" {
		return fmt.Errorf("%w: event_type is required", domain.ErrAIWebhookInvalid)
	}
	if event.TenantID == "" {
		return fmt.Errorf("%w: tenant_id is required", domain.ErrAIWebhookInvalid)
	}
	if event.RequestID == "" {
		return fmt.Errorf("%w: request_id is required", domain.ErrAIWebhookInvalid)
	}
	return nil
}

func parseAIWebhookTimestamp(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, fmt.Errorf("empty timestamp")
	}
	if unixSeconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Unix(unixSeconds, 0).UTC(), nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, err
	}
	return parsed.UTC(), nil
}

func normalizeHMACSignature(raw string) string {
	signature := strings.TrimSpace(raw)
	signature = strings.TrimPrefix(signature, "sha256=")
	signature = strings.TrimPrefix(signature, "hmac_sha256=")
	return strings.ToLower(strings.TrimSpace(signature))
}

func shouldProcessGenerationWebhook(eventType string) bool {
	switch eventType {
	case domain.AIEventArtifactReady,
		domain.AIEventFrameReady,
		domain.AIEventGenerationCompleted,
		domain.AIEventGenerationFailed,
		domain.AIEventUsageReported:
		return true
	default:
		return false
	}
}

func isAIResponseEvent(eventType string) bool {
	return eventType == domain.AIEventResponseCompleted || eventType == domain.AIEventResponseFailed
}

func topicForAIWebhookEvent(eventType string) string {
	switch eventType {
	case domain.AIEventResponseCompleted, domain.AIEventResponseFailed:
		return domain.TopicAIResponseReceived
	case domain.AIEventArtifactReady,
		domain.AIEventFrameReady,
		domain.AIEventGenerationCompleted,
		domain.AIEventGenerationFailed,
		domain.AIEventUsageReported:
		return eventType
	default:
		return ""
	}
}

func eventTimestamp(event domain.AIWebhookEvent, fallback func() time.Time) time.Time {
	if !event.Timestamp.IsZero() {
		return event.Timestamp.UTC()
	}
	if fallback == nil {
		return time.Now().UTC()
	}
	return fallback().UTC()
}
