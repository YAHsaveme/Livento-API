package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type LiveChatInputOptions struct {
	CallbackURL           string
	DefaultAISessionID    string
	OutputRequested       domain.LiveChatOutputRequested
	IdempotencyStore      domain.AIRequestRepository
	AIContextBuilder      LiveChatAIContextBuilder
	AllowAIWithoutContext bool
	IdempotencyLockTTL    time.Duration
	RequestTimeout        time.Duration
	RetryBackoffs         []time.Duration
	Clock                 func() time.Time
	BudgetGuard           *BudgetGuard
	AISessionResolver     AISessionResolver
	StreamBindingResolver StreamBindingResolver
	// OrderTracking is nil unless LIVENTO_ORDER_TRACKING_ENABLED is on ("chốt qua comment").
	OrderTracking *OrderTrackingService
	// OrderTrackingTimeout bounds the order step (default 2s); a timeout is a retryable error.
	OrderTrackingTimeout time.Duration
}

type StreamBindingResolver interface {
	GetStreamBinding(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeStreamBinding, error)
}

type AISessionResolver interface {
	ResolveAISessionID(ctx context.Context, tenantID, streamSessionID string) (string, error)
}

type LiveChatInputUsecase struct {
	runtime LiveInputRuntimeClient
	logger  *slog.Logger
	opts    LiveChatInputOptions
}

func NewLiveChatInputUsecase(runtime LiveInputRuntimeClient, logger *slog.Logger, opts LiveChatInputOptions) *LiveChatInputUsecase {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.OutputRequested == (domain.LiveChatOutputRequested{}) {
		opts.OutputRequested = domain.LiveChatOutputRequested{Text: true}
	}
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = 10 * time.Second
	}
	if opts.OrderTrackingTimeout <= 0 {
		opts.OrderTrackingTimeout = 2 * time.Second
	}
	if opts.IdempotencyLockTTL <= 0 {
		opts.IdempotencyLockTTL = 2 * time.Minute
	}
	if len(opts.RetryBackoffs) == 0 {
		opts.RetryBackoffs = []time.Duration{100 * time.Millisecond, 300 * time.Millisecond}
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	return &LiveChatInputUsecase{
		runtime: runtime,
		logger:  logger,
		opts:    opts,
	}
}

func (u *LiveChatInputUsecase) HandleChatEvent(ctx context.Context, event eventbus.Event) (result *domain.LiveChatInputResult, err error) {
	if event.EventType != domain.TopicChatMessageApproved {
		return &domain.LiveChatInputResult{
			Status:  "skipped",
			Reason:  "unsupported_event_type",
			EventID: event.EventID,
		}, nil
	}

	message, err := decodeChatMessage(event.Payload)
	if err != nil {
		return &domain.LiveChatInputResult{
			Status:  "skipped",
			Reason:  "invalid_payload",
			EventID: event.EventID,
		}, fmt.Errorf("%w: decode chat message: %v", domain.ErrLiveChatInputSkipped, err)
	}
	sourceTimeMissing := message.ReceivedAt.IsZero()
	message = normalizeChatMessage(event, message, u.opts.Clock())

	if shouldSkipModeratedMessage(message.Metadata) {
		return skippedResult(event, message, "moderation_blocked"), nil
	}
	if message.TenantID == "" || message.SessionID == "" || strings.TrimSpace(message.Message) == "" {
		return skippedResult(event, message, "missing_required_fields"), nil
	}
	if !utf8.ValidString(message.Message) || utf8.RuneCountInString(message.Message) > 1000 {
		return skippedResult(event, message, "comment_text_too_long_or_invalid_utf8"), nil
	}
	var binding *domain.AIRuntimeStreamBinding
	if u.opts.StreamBindingResolver != nil {
		binding, err = u.opts.StreamBindingResolver.GetStreamBinding(ctx, message.TenantID, message.SessionID)
		if err != nil {
			return skippedResult(event, message, "stream_binding_unavailable"), err
		}
	}
	if binding != nil && binding.Platform != "" && binding.ConnectedAccountID != "" && binding.ExternalSessionID != "" {
		if sourceTimeMissing || metadataBool(message.Metadata, "source_timestamp_generated", "source_message_id_generated") || message.PlatformMessageID == "" || message.UserID == "" ||
			!strings.EqualFold(message.Platform, binding.Platform) ||
			metadataString(message.Metadata, "platform_account_id") != binding.ConnectedAccountID ||
			metadataString(message.Metadata, "external_session_id") != binding.ExternalSessionID ||
			metadataString(message.Metadata, "moderation.status") != "approved" ||
			metadataString(message.Metadata, "moderation.queue_item_id") == "" {
			return skippedResult(event, message, "p0_provenance_missing_or_mismatched"), nil
		}
	}
	// "Chốt qua comment": recorded before context/budget/Q&A, but it never blocks Q&A. A store error is reported
	// only after the Q&A path ran, so the broker redelivers (the order step is idempotent by source, the Q&A step
	// by its own claim) without delaying the answer.
	if u.opts.OrderTracking != nil {
		accountID := metadataString(message.Metadata, "platform_account_id")
		if binding != nil && binding.ConnectedAccountID != "" {
			accountID = binding.ConnectedAccountID
		}
		if orderErr := u.trackOrderIntent(ctx, message, accountID); orderErr != nil {
			u.logger.Warn("order intent tracking failed; the event will be redelivered", "event_id", event.EventID,
				"tenant_id", message.TenantID, "session_id", message.SessionID, "error", orderErr)
			defer func() {
				if err == nil {
					err = fmt.Errorf("order intent tracking: %w", orderErr)
				}
			}()
		}
	}

	aiSessionID, err := u.resolveAISessionID(ctx, message)
	if err != nil {
		return &domain.LiveChatInputResult{
			Status:    "failed",
			Reason:    "runtime_session_resolution_failed",
			EventID:   event.EventID,
			TenantID:  message.TenantID,
			SessionID: message.SessionID,
		}, err
	}
	if aiSessionID == "" {
		return skippedResult(event, message, "missing_ai_session_id"), nil
	}

	requestID, idempotencyKey := resolveLiveChatRequestIdentity(event, message)
	aiContext, err := u.buildAIContext(ctx, event, message, requestID, idempotencyKey)
	if err != nil {
		if !u.opts.AllowAIWithoutContext {
			return &domain.LiveChatInputResult{
				Status:         "failed",
				Reason:         "context_build_failed",
				EventID:        event.EventID,
				RequestID:      requestID,
				IdempotencyKey: idempotencyKey,
				TenantID:       message.TenantID,
				SessionID:      message.SessionID,
				AISessionID:    aiSessionID,
			}, err
		}
		u.logger.Warn("failed to build AI context; continuing without context",
			"event_id", event.EventID,
			"tenant_id", message.TenantID,
			"session_id", message.SessionID,
			"error", err,
		)
	}

	request := u.buildRuntimeRequest(event, message, requestID, idempotencyKey, aiContext)
	if binding != nil && binding.Platform != "" && binding.ConnectedAccountID != "" && binding.ExternalSessionID != "" {
		request.ContractVersion = "p0.v1"
		request.BusinessSessionID = binding.StreamSessionID
		request.ConnectedAccountID = binding.ConnectedAccountID
		request.ExternalSessionID = binding.ExternalSessionID
		request.SourceMessageID = message.PlatformMessageID
		request.ModerationRef = metadataString(message.Metadata, "moderation.queue_item_id")
	}
	request, _, err = u.opts.BudgetGuard.EvaluateLiveChat(ctx, request)
	if err != nil {
		if errors.Is(err, domain.ErrBudgetLocked) {
			return &domain.LiveChatInputResult{
				Status: "skipped", Reason: "budget_locked", EventID: event.EventID,
				RequestID: request.RequestID, IdempotencyKey: request.IdempotencyKey,
				TenantID: message.TenantID, SessionID: message.SessionID, AISessionID: aiSessionID,
				Output: request.OutputRequested,
			}, nil
		}
		return &domain.LiveChatInputResult{
			Status: "failed", Reason: "budget_evaluation_failed", EventID: event.EventID,
			RequestID: request.RequestID, IdempotencyKey: request.IdempotencyKey,
			TenantID: message.TenantID, SessionID: message.SessionID, AISessionID: aiSessionID,
			Output: request.OutputRequested,
		}, err
	}
	claim, err := u.claimIdempotency(ctx, event, message, aiSessionID, request)
	if err != nil {
		return &domain.LiveChatInputResult{
			Status:         "failed",
			Reason:         "idempotency_claim_failed",
			EventID:        event.EventID,
			RequestID:      request.RequestID,
			IdempotencyKey: request.IdempotencyKey,
			TenantID:       message.TenantID,
			SessionID:      message.SessionID,
			AISessionID:    aiSessionID,
			Output:         request.OutputRequested,
		}, err
	}
	if claim != nil {
		if claim.Conflict {
			aiJobID := ""
			if claim.Record != nil {
				aiJobID = claim.Record.AIJobID
			}
			return &domain.LiveChatInputResult{
				Status:         "skipped",
				Reason:         "idempotency_conflict",
				EventID:        event.EventID,
				RequestID:      request.RequestID,
				IdempotencyKey: request.IdempotencyKey,
				TenantID:       message.TenantID,
				SessionID:      message.SessionID,
				AISessionID:    aiSessionID,
				AIJobID:        aiJobID,
				Output:         request.OutputRequested,
			}, nil
		}
		if !claim.Acquired {
			return duplicateResultFromAIRequest(event, claim.Record, request.OutputRequested), nil
		}
	}
	// The attempt number is this worker's claim identity, and it fences every
	// write below. It is read from the claim the store actually granted rather
	// than from the record we offered, so a reclaim resolves to the attempt
	// that owns the lease. It stays 0 only when there is no store at all, in
	// which case every write below is skipped anyway.
	claimAttempt := 0
	if claim != nil && claim.Record != nil {
		claimAttempt = claim.Record.AttemptCount
	}

	var response domain.LiveChatInputResponse
	attempts, err := u.withRetry(ctx, func(attemptCtx context.Context) error {
		var callErr error
		response, callErr = u.runtime.SubmitLiveInput(attemptCtx, aiSessionID, request)
		return callErr
	})
	if err != nil {
		return u.reportDeliveryFailure(ctx, event, message, aiSessionID, request, claimAttempt, attempts, err)
	}

	// The job id is the Runtime identity and has no logic here. What reaches the
	// ai_job_id column, the response payload (jsonb refuses NUL) and the result
	// is a sanitized copy bounded to the column width.
	response.AIJobID = truncateRunes(sanitizeRuntimeErrorDetail(response.AIJobID), 255)

	// A retryable outcome must not consume the stable identity: the claim is
	// released so a later attempt can still deliver.
	if domain.IsLiveChatStatusRetryable(response.Status) {
		u.releaseIdempotencyClaim(ctx, request, claimAttempt)
		return &domain.LiveChatInputResult{
			Status:         response.Status,
			Reason:         response.Reason,
			EventID:        event.EventID,
			RequestID:      request.RequestID,
			IdempotencyKey: request.IdempotencyKey,
			TenantID:       message.TenantID,
			SessionID:      message.SessionID,
			AISessionID:    aiSessionID,
			AIJobID:        response.AIJobID,
			Output:         request.OutputRequested,
			Attempts:       attempts,
		}, nil
	}

	// An outcome the Runtime refused outright is terminal, but it is NOT a
	// delivery: writing completed would claim the comment reached the host.
	// It is closed as non_deliverable with the Runtime's own reason, so a later
	// redelivery reports the truth instead of a false success.
	if domain.IsLiveChatStatusNonDeliverable(response.Status) {
		u.failIdempotency(ctx, request, claimAttempt, nonDeliverableCause(response), domain.AIRequestStatusNonDeliverable)
		u.opts.BudgetGuard.Release(ctx, request.TenantID, request.RequestID, "live_chat_non_deliverable")
		return &domain.LiveChatInputResult{
			Status:         response.Status,
			Reason:         firstNonEmpty(response.Reason, "ai_runtime_refused_delivery"),
			EventID:        event.EventID,
			RequestID:      request.RequestID,
			IdempotencyKey: request.IdempotencyKey,
			TenantID:       message.TenantID,
			SessionID:      message.SessionID,
			AISessionID:    aiSessionID,
			AIJobID:        response.AIJobID,
			Output:         request.OutputRequested,
			Attempts:       attempts,
		}, nil
	}

	if err := u.completeIdempotency(ctx, request, claimAttempt, response); err != nil {
		return &domain.LiveChatInputResult{
			Status:         "failed",
			Reason:         "idempotency_complete_failed",
			EventID:        event.EventID,
			RequestID:      request.RequestID,
			IdempotencyKey: request.IdempotencyKey,
			TenantID:       message.TenantID,
			SessionID:      message.SessionID,
			AISessionID:    aiSessionID,
			AIJobID:        response.AIJobID,
			Output:         request.OutputRequested,
			Attempts:       attempts,
		}, err
	}

	return &domain.LiveChatInputResult{
		Status:         firstNonEmpty(response.Status, domain.LiveChatDeliveryStatusUnknown),
		Reason:         response.Reason,
		EventID:        event.EventID,
		RequestID:      request.RequestID,
		IdempotencyKey: request.IdempotencyKey,
		TenantID:       message.TenantID,
		SessionID:      message.SessionID,
		AISessionID:    aiSessionID,
		AIJobID:        response.AIJobID,
		Output:         request.OutputRequested,
		Attempts:       attempts,
	}, nil
}

// trackOrderIntent bounds the order step by its own deadline and turns a panic into an error, so neither a slow
// store nor a bug in the order slice can hold or kill the Q&A path. Both outcomes are retryable.
func (u *LiveChatInputUsecase) trackOrderIntent(ctx context.Context, message domain.NormalizedChatMessage, accountID string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("order intent tracking panicked: %v", r)
		}
	}()
	orderCtx, cancel := context.WithTimeout(ctx, u.opts.OrderTrackingTimeout)
	defer cancel()
	return u.opts.OrderTracking.TrackComment(orderCtx, message, accountID)
}

// deliveryFailureReason names why the bounded retries ran out. An upstream 404
// is the case worth distinguishing: it means the session does not exist or has
// already ended, which a reader must not mistake for a flaky transport and a
// future attempt worth making.
func deliveryFailureReason(cause error) string {
	var httpErr *AIRuntimeHTTPError
	if errors.As(cause, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
		return "ai_runtime_session_not_found"
	}
	return "delivery_retry_exhausted"
}

// nonDeliverableCause turns a refused outcome into the error recorded on the
// durable identity. The Runtime's reason is the message, so the row explains
// itself long after the log has scrolled away.
func nonDeliverableCause(response domain.LiveChatInputResponse) error {
	return errors.New(cleanUpstreamText(firstNonEmpty(
		response.Reason,
		"ai runtime refused delivery: "+response.Status,
	)))
}

// reportDeliveryFailure turns a bounded retry exhaustion into an explicit,
// audited non-deliverable outcome instead of a silent drop. The stable
// identity is marked terminal so the work does not retry forever.
func (u *LiveChatInputUsecase) reportDeliveryFailure(
	ctx context.Context,
	event eventbus.Event,
	message domain.NormalizedChatMessage,
	aiSessionID string,
	request domain.LiveChatInputRequest,
	claimAttempt int,
	attempts int,
	cause error,
) (*domain.LiveChatInputResult, error) {
	u.failIdempotency(ctx, request, claimAttempt, cause, domain.AIRequestStatusNonDeliverable)
	u.opts.BudgetGuard.Release(ctx, request.TenantID, request.RequestID, "live_chat_runtime_failed")
	return &domain.LiveChatInputResult{
		Status:         domain.LiveChatDeliveryStatusNonDeliverable,
		Reason:         deliveryFailureReason(cause),
		EventID:        event.EventID,
		RequestID:      request.RequestID,
		IdempotencyKey: request.IdempotencyKey,
		TenantID:       message.TenantID,
		SessionID:      message.SessionID,
		AISessionID:    aiSessionID,
		Output:         request.OutputRequested,
		Attempts:       attempts,
	}, &domain.LiveChatRetryExhaustedError{Attempts: attempts, Cause: cause}
}

func (u *LiveChatInputUsecase) releaseIdempotencyClaim(ctx context.Context, request domain.LiveChatInputRequest, attemptCount int) {
	if u.opts.IdempotencyStore == nil {
		return
	}
	if _, err := u.opts.IdempotencyStore.ReleaseAIRequestClaim(ctx, request.TenantID, request.IdempotencyKey, attemptCount, u.opts.Clock()); err != nil {
		u.logger.Warn("failed to release AI request claim for a retryable delivery outcome",
			"request_id", request.RequestID,
			"idempotency_key", request.IdempotencyKey,
			"error", err,
		)
	}
}

func (u *LiveChatInputUsecase) claimIdempotency(
	ctx context.Context,
	event eventbus.Event,
	message domain.NormalizedChatMessage,
	aiSessionID string,
	request domain.LiveChatInputRequest,
) (*domain.AIRequestClaim, error) {
	if u.opts.IdempotencyStore == nil {
		return nil, nil
	}

	requestPayload, err := marshalToMap(request)
	if err != nil {
		return nil, fmt.Errorf("build ai request idempotency payload: %w", err)
	}
	now := u.opts.Clock()
	record := &domain.AIRequestRecord{
		TenantID:       message.TenantID,
		StreamID:       message.SessionID,
		RequestID:      request.RequestID,
		IdempotencyKey: request.IdempotencyKey,
		AISessionID:    aiSessionID,
		SourceEventID:  event.EventID,
		EventType:      event.EventType,
		Status:         domain.AIRequestStatusProcessing,
		PayloadHash:    runtimePayloadHash(aiSessionID, request),
		RequestPayload: requestPayload,
		AttemptCount:   1,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	return u.opts.IdempotencyStore.ClaimAIRequest(ctx, record, now.Add(u.opts.IdempotencyLockTTL))
}

func (u *LiveChatInputUsecase) completeIdempotency(ctx context.Context, request domain.LiveChatInputRequest, attemptCount int, response domain.LiveChatInputResponse) error {
	if u.opts.IdempotencyStore == nil {
		return nil
	}
	responsePayload, err := marshalToMap(response)
	if err != nil {
		return fmt.Errorf("build ai request response payload: %w", err)
	}
	_, err = u.opts.IdempotencyStore.CompleteAIRequest(ctx, request.TenantID, request.IdempotencyKey, attemptCount, domain.AIRequestCompletion{
		AIJobID:         response.AIJobID,
		ResponsePayload: responsePayload,
		CompletedAt:     u.opts.Clock(),
	})
	if err != nil {
		return fmt.Errorf("complete ai request idempotency record: %w", err)
	}
	return nil
}

func (u *LiveChatInputUsecase) failIdempotency(ctx context.Context, request domain.LiveChatInputRequest, attemptCount int, cause error, status domain.AIRequestStatus) {
	if u.opts.IdempotencyStore == nil || cause == nil {
		return
	}
	_, err := u.opts.IdempotencyStore.FailAIRequest(ctx, request.TenantID, request.IdempotencyKey, attemptCount, domain.AIRequestFailure{
		ErrorMessage: cause.Error(),
		FailedAt:     u.opts.Clock(),
		Status:       status,
	})
	if err != nil {
		u.logger.Warn("failed to mark AI request idempotency record as failed",
			"request_id", request.RequestID,
			"idempotency_key", request.IdempotencyKey,
			"error", err,
		)
	}
}

func (u *LiveChatInputUsecase) buildAIContext(
	ctx context.Context,
	event eventbus.Event,
	message domain.NormalizedChatMessage,
	requestID string,
	idempotencyKey string,
) (*domain.AIContextEnvelope, error) {
	if u.opts.AIContextBuilder == nil {
		return nil, nil
	}
	return u.opts.AIContextBuilder.BuildLiveChatContext(ctx, event, message, requestID, idempotencyKey)
}

func (u *LiveChatInputUsecase) buildRuntimeRequest(
	event eventbus.Event,
	message domain.NormalizedChatMessage,
	requestID string,
	idempotencyKey string,
	aiContext *domain.AIContextEnvelope,
) domain.LiveChatInputRequest {
	output := resolveOutputRequested(message.Metadata, u.opts.OutputRequested)

	return domain.LiveChatInputRequest{
		RequestID:      requestID,
		IdempotencyKey: idempotencyKey,
		TenantID:       message.TenantID,
		TraceID:        firstNonEmpty(message.CorrelationID, event.CorrelationID),
		CallbackURL:    u.opts.CallbackURL,
		StreamID:       message.SessionID,
		Input: domain.LiveChatInput{
			Type:              domain.LiveChatInputType,
			Platform:          firstNonEmpty(message.Platform, message.Source, "unknown"),
			PlatformMessageID: firstNonEmpty(message.PlatformMessageID, message.MessageID),
			MessageID:         firstNonEmpty(message.MessageID, message.PlatformMessageID),
			UserID:            message.UserID,
			UserName:          message.UserName,
			Message:           message.Message,
			Language:          message.Language,
			ReceivedAt:        message.ReceivedAt,
			Metadata:          cloneMap(message.Metadata),
		},
		OutputRequested: output,
		Context:         aiContext,
		Metadata: map[string]any{
			"source_event_id":   event.EventID,
			"source_event_type": event.EventType,
			"correlation_id":    firstNonEmpty(message.CorrelationID, event.CorrelationID),
		},
	}
}

func resolveLiveChatRequestIdentity(event eventbus.Event, message domain.NormalizedChatMessage) (string, string) {
	requestID := firstNonEmpty(message.RequestID, "req_chat_"+shortHash(event.EventID, message.IdempotencyKey, message.Message))
	idempotencyKey := firstNonEmpty(message.IdempotencyKey, event.EventID, strings.Join([]string{
		"chat",
		message.TenantID,
		message.SessionID,
		message.Platform,
		message.PlatformMessageID,
	}, ":"))
	return requestID, idempotencyKey
}

// withRetry runs fn up to 1+len(RetryBackoffs) times and reports how many
// attempts were spent, so exhaustion can be stated explicitly rather than
// surfacing as an opaque last error.
func (u *LiveChatInputUsecase) withRetry(ctx context.Context, fn func(context.Context) error) (int, error) {
	var lastErr error
	for attempt := 0; attempt <= len(u.opts.RetryBackoffs); attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, u.opts.RequestTimeout)
		lastErr = fn(attemptCtx)
		cancel()
		if lastErr == nil {
			return attempt + 1, nil
		}
		if attempt == len(u.opts.RetryBackoffs) {
			break
		}

		u.logger.Warn("AI runtime live input call failed; retrying", "attempt", attempt+1, "error", lastErr)
		timer := time.NewTimer(u.opts.RetryBackoffs[attempt])
		select {
		case <-ctx.Done():
			timer.Stop()
			return attempt + 1, ctx.Err()
		case <-timer.C:
		}
	}
	return len(u.opts.RetryBackoffs) + 1, lastErr
}

func decodeChatMessage(payload any) (domain.NormalizedChatMessage, error) {
	var message domain.NormalizedChatMessage
	if payload == nil {
		return message, errors.New("payload is nil")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return message, err
	}
	if err := json.Unmarshal(body, &message); err != nil {
		return message, err
	}
	return message, nil
}

func normalizeChatMessage(event eventbus.Event, message domain.NormalizedChatMessage, now time.Time) domain.NormalizedChatMessage {
	message.TenantID = firstNonEmpty(message.TenantID, event.TenantID)
	message.SessionID = firstNonEmpty(message.SessionID, message.StreamID, event.SessionID)
	message.StreamID = firstNonEmpty(message.StreamID, message.SessionID)
	if message.Message == "" {
		message.Message = message.NormalizedText
	}
	message.NormalizedText = normalizeText(message.Message)
	message.Platform = strings.ToLower(firstNonEmpty(message.Platform, message.Source, "unknown"))
	message.Source = firstNonEmpty(message.Source, message.Platform)
	message.PlatformMessageID = firstNonEmpty(message.PlatformMessageID, message.MessageID)
	message.MessageID = firstNonEmpty(message.MessageID, message.PlatformMessageID)
	message.CorrelationID = firstNonEmpty(message.CorrelationID, event.CorrelationID)
	if message.ReceivedAt.IsZero() {
		if !event.OccurredAt.IsZero() {
			message.ReceivedAt = event.OccurredAt.UTC()
		} else {
			message.ReceivedAt = now
		}
	}
	return message
}

func shouldSkipModeratedMessage(metadata map[string]any) bool {
	return metadataBool(metadata,
		"blocked",
		"moderation.blocked",
		"moderation.is_blocked",
		"policy.blocked",
		"moderation.escalated",
		"policy.escalated",
	) || moderationStatusBlocksAI(metadataString(metadata, "moderation_status", "moderation.status", "policy.status"))
}

func moderationStatusBlocksAI(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "blocked", "escalated", "in_review", "rejected":
		return true
	default:
		return false
	}
}

func resolveAISessionID(message domain.NormalizedChatMessage, fallback string) string {
	return firstNonEmpty(
		message.AISessionID,
		metadataString(message.Metadata,
			"ai_session_id",
			"ai.session_id",
			"ai.ai_session_id",
			"runtime.ai_session_id",
			"runtime.session_id",
			"session.ai_session_id",
			"livento.ai_session_id",
		),
		fallback,
	)
}

func (u *LiveChatInputUsecase) resolveAISessionID(ctx context.Context, message domain.NormalizedChatMessage) (string, error) {
	explicit := resolveAISessionID(message, "")
	if explicit != "" {
		return explicit, nil
	}
	if u.opts.AISessionResolver != nil {
		resolved, err := u.opts.AISessionResolver.ResolveAISessionID(ctx, message.TenantID, message.SessionID)
		if err == nil {
			if resolved = strings.TrimSpace(resolved); resolved != "" {
				return resolved, nil
			}
		} else if !errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
			return "", fmt.Errorf("resolve AI runtime session: %w", err)
		}
	}
	return strings.TrimSpace(u.opts.DefaultAISessionID), nil
}

func resolveOutputRequested(metadata map[string]any, fallback domain.LiveChatOutputRequested) domain.LiveChatOutputRequested {
	output := fallback
	if value, ok := metadataBoolPtr(metadata, "output_requested.text", "output.text", "ai_output.text"); ok {
		output.Text = value
	}
	if value, ok := metadataBoolPtr(metadata, "output_requested.audio", "output.audio", "ai_output.audio"); ok {
		output.Audio = value
	}
	if value, ok := metadataBoolPtr(metadata, "output_requested.video", "output.video", "ai_output.video"); ok {
		output.Video = value
	}
	if !output.Text && !output.Audio && !output.Video {
		output.Text = true
	}
	return output
}

func skippedResult(event eventbus.Event, message domain.NormalizedChatMessage, reason string) *domain.LiveChatInputResult {
	return &domain.LiveChatInputResult{
		Status:         "skipped",
		Reason:         reason,
		EventID:        event.EventID,
		RequestID:      firstNonEmpty(message.RequestID, event.EventID),
		IdempotencyKey: message.IdempotencyKey,
		TenantID:       firstNonEmpty(message.TenantID, event.TenantID),
		SessionID:      firstNonEmpty(message.SessionID, event.SessionID),
	}
}

func duplicateResultFromAIRequest(event eventbus.Event, record *domain.AIRequestRecord, output domain.LiveChatOutputRequested) *domain.LiveChatInputResult {
	if record == nil {
		return &domain.LiveChatInputResult{
			Status:  "duplicate",
			Reason:  "idempotency_duplicate",
			EventID: event.EventID,
			Output:  output,
		}
	}
	reason := "idempotency_duplicate"
	switch record.Status {
	case domain.AIRequestStatusCompleted:
		reason = "already_completed"
	case domain.AIRequestStatusProcessing:
		reason = "already_processing"
	case domain.AIRequestStatusSkipped:
		reason = "already_skipped"
	case domain.AIRequestStatusFailed:
		reason = "previously_failed"
	case domain.AIRequestStatusNonDeliverable:
		reason = "already_non_deliverable"
	}
	return &domain.LiveChatInputResult{
		Status:         "duplicate",
		Reason:         reason,
		EventID:        firstNonEmpty(event.EventID, record.SourceEventID),
		RequestID:      record.RequestID,
		IdempotencyKey: record.IdempotencyKey,
		TenantID:       record.TenantID,
		SessionID:      record.StreamID,
		AISessionID:    record.AISessionID,
		AIJobID:        record.AIJobID,
		Output:         output,
	}
}

func runtimePayloadHash(aiSessionID string, request domain.LiveChatInputRequest) string {
	semanticPayload := struct {
		TenantID        string                         `json:"tenant_id"`
		StreamID        string                         `json:"stream_id"`
		AISessionID     string                         `json:"ai_session_id"`
		CallbackURL     string                         `json:"callback_url,omitempty"`
		Input           domain.LiveChatInput           `json:"input"`
		OutputRequested domain.LiveChatOutputRequested `json:"output_requested"`
	}{
		TenantID:        request.TenantID,
		StreamID:        request.StreamID,
		AISessionID:     aiSessionID,
		CallbackURL:     request.CallbackURL,
		Input:           request.Input,
		OutputRequested: request.OutputRequested,
	}
	body, _ := json.Marshal(semanticPayload)
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func marshalToMap(value any) (map[string]any, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 || string(body) == "null" {
		return nil, nil
	}
	out := map[string]any{}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func metadataString(metadata map[string]any, keys ...string) string {
	value, _ := metadataValue(metadata, keys...)
	if str, ok := value.(string); ok {
		return strings.TrimSpace(str)
	}
	return ""
}

func metadataBool(metadata map[string]any, keys ...string) bool {
	value, ok := metadataBoolPtr(metadata, keys...)
	return ok && value
}

func metadataBoolPtr(metadata map[string]any, keys ...string) (bool, bool) {
	value, ok := metadataValue(metadata, keys...)
	if !ok {
		return false, false
	}
	switch v := value.(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "y", "on":
			return true, true
		case "false", "0", "no", "n", "off":
			return false, true
		default:
			return false, false
		}
	case float64:
		return v != 0, true
	case int:
		return v != 0, true
	default:
		return false, false
	}
}

func metadataValue(metadata map[string]any, keys ...string) (any, bool) {
	if len(metadata) == 0 {
		return nil, false
	}
	for _, key := range keys {
		current := any(metadata)
		found := true
		for _, part := range strings.Split(key, ".") {
			m, ok := current.(map[string]any)
			if !ok {
				found = false
				break
			}
			current, ok = m[part]
			if !ok {
				found = false
				break
			}
		}
		if found {
			return current, true
		}
	}
	return nil, false
}

func cloneMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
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

func shortHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:16]
}
