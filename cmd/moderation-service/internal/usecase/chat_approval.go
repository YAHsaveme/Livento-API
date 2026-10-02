package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

// DefaultChatApprovalHardExpiry is the Runtime ingestion rule: backend_service
// application/platform_events/models.py MAX_STALENESS_SEC = 24h, enforced in
// ingestion.py _reject_reason as |now - occurred_at| > 24h -> reason
// occurred_at_out_of_range. An approval older than this would be rejected by
// the Runtime, so it is recorded approved_not_delivered(hard_expired) instead of
// published. The Runtime Director selection window (75s, director/config.py
// selection_window_sec) is a later, separate Q&A horizon that does not reject
// the event; it is not mirrored here. Configurable
// (MODERATION_CHAT_APPROVAL_HARD_EXPIRY); keep in step with the Runtime value.
const DefaultChatApprovalHardExpiry = 24 * time.Hour

// DefaultChatApprovalExpiryMargin is the safety margin the relay and the
// decision keep before the Runtime's 24h ingestion limit: an approval older than
// HardExpiry-margin is recorded not_delivered(hard_expired) instead of being
// published only to be rejected by the Runtime (clock skew, Kafka and relay
// latency). Configurable (MODERATION_CHAT_APPROVAL_EXPIRY_MARGIN); a negative
// value disables it, and a margin not smaller than the hard expiry is ignored.
const DefaultChatApprovalExpiryMargin = 5 * time.Minute

// effectiveHardExpiry is the age beyond which an approval is not delivered.
func effectiveHardExpiry(hardExpiry, margin time.Duration) time.Duration {
	if margin == 0 {
		margin = DefaultChatApprovalExpiryMargin
	}
	if margin < 0 || margin >= hardExpiry {
		return hardExpiry
	}
	return hardExpiry - margin
}

// chatApprovalIneligible reports why an approved chat item can no longer be
// delivered to the AI, or "". The hard expiry is measured from the ORIGINAL
// comment time and never reset by the approval time. A session that is not
// live, or whose bound account/external live differs from the comment's, is
// not a delivery target.
func chatApprovalIneligible(now time.Time, hardExpiry time.Duration, approval *domain.ChatApproval, session domain.ChatSessionState) string {
	if approval.ReceivedAt == nil || approval.ReceivedAt.IsZero() {
		return domain.NotDeliveredMissingOriginalTime
	}
	if age := now.Sub(*approval.ReceivedAt); age > hardExpiry || age < -hardExpiry {
		return domain.NotDeliveredHardExpired
	}
	if !session.Found || !strings.EqualFold(strings.TrimSpace(session.Status), "live") {
		return domain.NotDeliveredSessionNotLive
	}
	if !strings.EqualFold(session.Platform, approval.Platform) ||
		session.PlatformAccountID != approval.PlatformAccountID ||
		session.ExternalSessionID != approval.ExternalSessionID {
		return domain.NotDeliveredBindingInactive
	}
	return ""
}

func buildNotDeliveredEvent(item *domain.ModerationQueueItem, actorID, reason, stage, approvedEventID string, now time.Time) *domain.QueueEvent {
	return buildEvent(item, domain.EventApprovedNotDelivered, domain.StatusApproved, domain.StatusApproved, actorID, reason, map[string]any{
		"reason":            reason,
		"stage":             stage,
		"approved_event_id": approvedEventID,
		"delivered":         false,
	}, now)
}

// approveChatItem is the only path that approves a chat item. In one
// transaction it records the queue decision and either a pending publication
// (one approved event, deterministic identity) or an audited non-delivery.
func (u *queueUsecase) approveChatItem(ctx context.Context, item *domain.ModerationQueueItem, fromStatus domain.QueueStatus, decisionEvent *domain.QueueEvent, actorID string, now time.Time) error {
	store, ok := u.repo.(domain.ChatApprovalStore)
	if !ok {
		return domain.ErrChatApprovalUnavailable
	}
	approval, err := store.GetChatApproval(ctx, item.TenantID, item.ID)
	if err != nil && !errors.Is(err, domain.ErrChatApprovalNotFound) {
		return err
	}
	decision := domain.ChatApprovalDecision{DecidedAt: now}
	reason := domain.NotDeliveredNoCanonicalMessage
	eventID := approvedEventID(item)
	if approval != nil {
		eventID = approval.ApprovedEventID
		if approval.Status != domain.ChatApprovalAwaiting {
			return domain.ErrTerminalStatus
		}
		session, err := store.GetChatSessionState(ctx, item.TenantID, approval.SessionID)
		if err != nil {
			return err
		}
		reason = chatApprovalIneligible(now, effectiveHardExpiry(u.hardExpiry, u.expiryMargin), approval, session)
		decision.Approval = approval
	}
	if reason != "" {
		decision.Status, decision.Reason = domain.ChatApprovalNotDelivered, reason
		decision.NotDeliveredEvent = buildNotDeliveredEvent(item, actorID, reason, "decision", eventID, now)
	} else {
		decision.Status = domain.ChatApprovalPending
		decision.Payload = manualApprovedPayload(approval.Payload, item, actorID, now)
	}
	return store.DecideChatApproval(ctx, item, fromStatus, decisionEvent, decision)
}

// manualApprovedPayload turns the stored gate payload into the approved-event
// payload: the original message, time, provenance and binding, with the
// moderation block flipped to approved (the consumer's p0 provenance check).
func manualApprovedPayload(stored map[string]any, item *domain.ModerationQueueItem, reviewerID string, now time.Time) map[string]any {
	payload := cloneMetadata(stored)
	metadata := cloneMetadata(asMap(payload["metadata"]))
	if metadata == nil {
		metadata = map[string]any{}
	}
	moderation := cloneMetadata(asMap(metadata["moderation"]))
	if moderation == nil {
		moderation = map[string]any{}
	}
	moderation["status"] = string(domain.StatusApproved)
	moderation["approved"] = true
	moderation["blocked"] = false
	moderation["escalated"] = false
	moderation["passed"] = true
	moderation["action"] = "manual_approve"
	moderation["manual"] = true
	moderation["reviewer_id"] = reviewerID
	moderation["decided_at"] = now.UTC().Format(time.RFC3339Nano)
	moderation["queue_item_id"] = item.ID
	metadata["moderation"] = moderation
	payload["metadata"] = metadata
	return payload
}

func asMap(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

// ChatApprovalRelayOptions configures the relay that publishes manual approvals.
type ChatApprovalRelayOptions struct {
	ApprovedTopic string
	Clock         Clock
	HardExpiry    time.Duration
	// ExpiryMargin: see DefaultChatApprovalExpiryMargin (zero = default).
	ExpiryMargin time.Duration
	Lease        time.Duration
	BatchSize    int
	Logger       *slog.Logger
}

// ChatApprovalRelay publishes pending manual approvals to the approved topic.
// Eligibility is checked again at relay time. Publication is at-least-once with
// the deterministic approved-event identity, so a crash between publish and
// the published mark re-publishes the same identity and the AI input path
// deduplicates it.
type ChatApprovalRelay struct {
	store     domain.ChatApprovalStore
	publisher ChatDecisionPublisher
	opts      ChatApprovalRelayOptions
}

func NewChatApprovalRelay(store domain.ChatApprovalStore, publisher ChatDecisionPublisher, opts ChatApprovalRelayOptions) *ChatApprovalRelay {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if strings.TrimSpace(opts.ApprovedTopic) == "" {
		opts.ApprovedTopic = domain.TopicChatMessageApproved
	}
	if opts.HardExpiry <= 0 {
		opts.HardExpiry = DefaultChatApprovalHardExpiry
	}
	if opts.Lease <= 0 {
		opts.Lease = time.Minute
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = 20
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &ChatApprovalRelay{store: store, publisher: publisher, opts: opts}
}

// RunOnce claims and resolves one batch and returns how many rows it handled.
func (r *ChatApprovalRelay) RunOnce(ctx context.Context) (int, error) {
	now := r.opts.Clock.Now()
	claimed, err := r.store.ClaimChatApprovals(ctx, now, r.opts.Lease, r.opts.BatchSize)
	if err != nil {
		return 0, fmt.Errorf("claim chat approvals: %w", err)
	}
	var firstErr error
	for _, approval := range claimed {
		if err := r.resolve(ctx, approval); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return len(claimed), firstErr
}

func (r *ChatApprovalRelay) resolve(ctx context.Context, approval *domain.ChatApproval) error {
	now := r.opts.Clock.Now()
	session, err := r.store.GetChatSessionState(ctx, approval.TenantID, approval.SessionID)
	if err != nil {
		_ = r.store.FailChatApproval(ctx, approval.ID, "session state: "+err.Error())
		return fmt.Errorf("chat approval %s session state: %w", approval.ID, err)
	}
	reason := chatApprovalIneligible(now, effectiveHardExpiry(r.opts.HardExpiry, r.opts.ExpiryMargin), approval, session)
	if approval.ItemDeleted {
		reason = domain.NotDeliveredItemDeleted
	}
	if reason != "" {
		event := buildNotDeliveredEvent(&domain.ModerationQueueItem{ID: approval.ItemID, TenantID: approval.TenantID}, "system:chat_approval_relay", reason, "relay", approval.ApprovedEventID, now)
		r.opts.Logger.Warn("manual chat approval not delivered", "item_id", approval.ItemID, "reason", reason, "approved_event_id", approval.ApprovedEventID)
		return r.store.CompleteNotDeliveredChatApproval(ctx, approval.ID, reason, event, now)
	}
	if r.publisher == nil {
		return errors.New("approved chat publisher is not configured")
	}
	event := eventbus.Event{
		EventID:       approval.ApprovedEventID,
		EventType:     domain.TopicChatMessageApproved,
		EventVersion:  domain.ChatEventVersion,
		TenantID:      approval.TenantID,
		SessionID:     approval.SessionID,
		CorrelationID: approval.CorrelationID,
		OccurredAt:    now.UTC(),
		Payload:       approval.Payload,
	}
	if err := r.publisher.Publish(ctx, r.opts.ApprovedTopic, event); err != nil {
		_ = r.store.FailChatApproval(ctx, approval.ID, "publish: "+err.Error())
		return fmt.Errorf("publish manual chat approval %s: %w", approval.ID, err)
	}
	return r.store.CompletePublishedChatApproval(ctx, approval.ID, now)
}

// Run polls until ctx is done. Errors are logged and retried on the next tick.
func (r *ChatApprovalRelay) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if n, err := r.RunOnce(ctx); err != nil && ctx.Err() == nil {
			r.opts.Logger.Error("chat approval relay failed", "handled", n, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
