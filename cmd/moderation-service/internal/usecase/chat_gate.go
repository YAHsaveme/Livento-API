package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/cmd/moderation-service/internal/ruleengine"
	"github.com/livento/livento/pkg/eventbus"
)

const chatGateActor = "system:moderation_chat_gate"

type ChatDecisionPublisher interface {
	Publish(ctx context.Context, topic string, event eventbus.Event) error
}

type ChatModerationGateOptions struct {
	ApprovedTopic string
	Clock         Clock
	RuleEngine    RuleEvaluator
}

type ChatModerationResult struct {
	QueueItem *domain.ModerationQueueItem
	Duplicate bool
	Published bool
	Skipped   bool
}

// ChatModerationGate is the only bridge from raw platform chat to the AI chat
// input topic. A decision is persisted before an allowed message is published.
type ChatModerationGate struct {
	repo          domain.QueueRepository
	publisher     ChatDecisionPublisher
	approvedTopic string
	clock         Clock
	ruleEngine    RuleEvaluator
}

func NewChatModerationGate(repo domain.QueueRepository, publisher ChatDecisionPublisher, opts ChatModerationGateOptions) *ChatModerationGate {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.RuleEngine == nil {
		opts.RuleEngine, _ = ruleengine.NewDefaultEngine()
	}
	if strings.TrimSpace(opts.ApprovedTopic) == "" {
		opts.ApprovedTopic = domain.TopicChatMessageApproved
	}
	return &ChatModerationGate{
		repo:          repo,
		publisher:     publisher,
		approvedTopic: strings.TrimSpace(opts.ApprovedTopic),
		clock:         opts.Clock,
		ruleEngine:    opts.RuleEngine,
	}
}

func (g *ChatModerationGate) Handle(ctx context.Context, event eventbus.Event) error {
	_, err := g.Moderate(ctx, event)
	return err
}

func (g *ChatModerationGate) Moderate(ctx context.Context, event eventbus.Event) (*ChatModerationResult, error) {
	if strings.TrimSpace(event.EventType) != domain.TopicChatMessageReceived {
		return &ChatModerationResult{Skipped: true}, nil
	}
	if g == nil || g.repo == nil {
		return nil, errors.New("chat moderation queue repository is not configured")
	}

	message, rawPayload, err := decodeNormalizedChatMessage(event.Payload)
	if err != nil {
		return nil, fmt.Errorf("decode raw chat event %q: %w", event.EventID, err)
	}
	if err := normalizeAndValidateChatEnvelope(event, &message); err != nil {
		return nil, err
	}

	now := g.clock.Now()
	content := firstNonEmpty(message.NormalizedText, message.Message)
	evaluation := g.evaluate(message, content)
	item := buildChatQueueItem(event, message, content, evaluation, now)
	if err := validateItem(item); err != nil {
		return nil, err
	}

	queueEvent := buildEvent(item, domain.EventCreated, "", item.Status, chatGateActor, item.DecisionReason, map[string]any{
		"automated":       true,
		"action":          string(evaluation.Action),
		"source_event_id": strings.TrimSpace(event.EventID),
	}, now)
	result := &ChatModerationResult{QueueItem: item}
	if err := g.persist(ctx, event, message, rawPayload, item, queueEvent, now); err != nil {
		if !errors.Is(err, domain.ErrDuplicateItem) {
			return nil, fmt.Errorf("persist chat moderation decision: %w", err)
		}
		existing, findErr := g.findDuplicate(ctx, item)
		if findErr != nil {
			return nil, fmt.Errorf("load duplicate chat moderation decision: %w", findErr)
		}
		if !sameModeratedMessage(existing, item) {
			return nil, fmt.Errorf("%w: idempotency key was already used for different chat content", domain.ErrDuplicateItem)
		}
		item = existing
		result.QueueItem = existing
		result.Duplicate = true
	}

	if item.Status != domain.StatusApproved {
		return result, nil
	}
	if result.Duplicate {
		// A duplicate whose item has a ledger row was approved manually: the
		// relay owns its publication (eligibility re-check, audited
		// non-delivery), so the gate must not publish the same event ID again.
		// Legacy approved duplicates without a ledger row publish as before.
		if store, ok := g.repo.(domain.ChatApprovalStore); ok {
			_, lerr := store.GetChatApproval(ctx, item.TenantID, item.ID)
			if lerr == nil {
				return result, nil
			}
			if !errors.Is(lerr, domain.ErrChatApprovalNotFound) {
				return nil, fmt.Errorf("load chat approval ledger for duplicate: %w", lerr)
			}
		}
	}
	if g.publisher == nil {
		return nil, errors.New("approved chat publisher is not configured")
	}
	approvedEvent := buildApprovedChatEvent(event, message, rawPayload, item, now)
	if err := g.publisher.Publish(ctx, g.approvedTopic, approvedEvent); err != nil {
		return nil, fmt.Errorf("publish approved chat event: %w", err)
	}
	result.Published = true
	return result, nil
}

// persist stores the decision. An item that stays reviewable (not approved, not
// blocked) also stores the canonical approved-event payload in the chat approval
// ledger in the same transaction, so a later manual approval can publish the
// original message (original time, provenance, binding) or record an audited
// non-delivery. Without a durable store the item is still persisted and a
// manual approval will record no_canonical_message instead of publishing.
func (g *ChatModerationGate) persist(ctx context.Context, event eventbus.Event, message domain.NormalizedChatMessage, rawPayload map[string]any, item *domain.ModerationQueueItem, queueEvent *domain.QueueEvent, now time.Time) error {
	store, ok := g.repo.(domain.ChatApprovalStore)
	if !ok || item.Status == domain.StatusApproved || item.Status == domain.StatusBlocked {
		return g.repo.Create(ctx, item, queueEvent)
	}
	approved := buildApprovedChatEvent(event, message, rawPayload, item, now)
	payload, _ := approved.Payload.(map[string]any)
	approval := &domain.ChatApproval{
		ID:                uuid.New().String(),
		TenantID:          item.TenantID,
		ItemID:            item.ID,
		SessionID:         message.SessionID,
		ApprovedEventID:   approved.EventID,
		CorrelationID:     approved.CorrelationID,
		Platform:          message.Platform,
		PlatformAccountID: metadataText(message.Metadata, "platform_account_id"),
		ExternalSessionID: metadataText(message.Metadata, "external_session_id"),
		Payload:           payload,
		Status:            domain.ChatApprovalAwaiting,
		CreatedAt:         now,
	}
	// A platform-generated timestamp is not the original comment time.
	if generated, _ := message.Metadata["source_timestamp_generated"].(bool); !message.ReceivedAt.IsZero() && !generated {
		receivedAt := message.ReceivedAt.UTC()
		approval.ReceivedAt = &receivedAt
	}
	return store.CreateChatGateItem(ctx, item, queueEvent, approval)
}

func metadataText(metadata map[string]any, key string) string {
	value, _ := metadata[key].(string)
	return strings.TrimSpace(value)
}

func (g *ChatModerationGate) evaluate(message domain.NormalizedChatMessage, content string) *domain.RuleEvaluationResult {
	if g.ruleEngine == nil {
		return &domain.RuleEvaluationResult{
			Version:   ruleengine.Version,
			Action:    domain.RuleActionAllow,
			Severity:  domain.SeverityLow,
			RiskScore: 0,
			Passed:    true,
		}
	}
	return convertRuleResult(g.ruleEngine.Evaluate(ruleengine.Input{
		Platform:        message.Platform,
		SourceType:      domain.SourceTypeChatMessage,
		SubjectType:     domain.SubjectTypeComment,
		ContentText:     content,
		ContentLanguage: message.Language,
		Metadata:        cloneMetadata(message.Metadata),
	}))
}

func (g *ChatModerationGate) findDuplicate(ctx context.Context, candidate *domain.ModerationQueueItem) (*domain.ModerationQueueItem, error) {
	if candidate.IdempotencyKey != "" {
		existing, err := g.repo.GetByIdempotencyKey(ctx, candidate.TenantID, candidate.IdempotencyKey)
		if err == nil {
			return existing, nil
		}
		if !errors.Is(err, domain.ErrQueueItemNotFound) {
			return nil, err
		}
	}
	if candidate.SourceID != "" {
		return g.repo.GetBySource(ctx, candidate.TenantID, candidate.SourceType, candidate.SourceID)
	}
	return nil, domain.ErrDuplicateItem
}

func buildChatQueueItem(event eventbus.Event, message domain.NormalizedChatMessage, content string, evaluation *domain.RuleEvaluationResult, now time.Time) *domain.ModerationQueueItem {
	status := chatDecisionStatus(evaluation)
	metadata := mergeModerationMetadata(message.Metadata, evaluation)
	metadata["source_event_id"] = strings.TrimSpace(event.EventID)
	metadata["source_event_type"] = strings.TrimSpace(event.EventType)
	metadata["correlation_id"] = firstNonEmpty(event.CorrelationID, message.CorrelationID)
	metadata["request_id"] = strings.TrimSpace(message.RequestID)
	setModerationDecisionMetadata(metadata, status, evaluation, "")

	severity := evaluation.Severity
	if severity == "" {
		severity = domain.SeverityMedium
	}
	priority := evaluation.Priority
	if priority < 0 {
		priority = 0
	}
	if priority > 100 {
		priority = 100
	}
	riskScore := evaluation.RiskScore
	decisionReason := strings.TrimSpace(evaluation.PolicyReason)
	if decisionReason == "" {
		decisionReason = "rule_engine:" + string(evaluation.Action)
	}

	item := &domain.ModerationQueueItem{
		ID:         uuid.New().String(),
		TenantID:   message.TenantID,
		SessionID:  message.SessionID,
		Platform:   message.Platform,
		SourceType: domain.SourceTypeChatMessage,
		SourceID: stableChatKey("chat:",
			message.TenantID,
			message.SessionID,
			message.Platform,
			firstNonEmpty(message.PlatformMessageID, message.MessageID, message.IdempotencyKey),
		),
		ExternalEventID: compactExternalID(firstNonEmpty(event.EventID, message.EventID)),
		IdempotencyKey: stableChatKey("chat-gate:",
			message.TenantID,
			message.IdempotencyKey,
		),
		SubjectType:     domain.SubjectTypeComment,
		SubjectID:       compactExternalID(firstNonEmpty(message.PlatformMessageID, message.MessageID)),
		AuthorID:        compactExternalID(message.UserID),
		AuthorUsername:  compactExternalID(message.UserName),
		ContentText:     content,
		ContentLanguage: strings.TrimSpace(message.Language),
		ContentHash:     contentHash(content),
		Categories:      normalizeCategories(evaluation.Categories),
		Severity:        severity,
		Priority:        priority,
		Status:          status,
		RiskScore:       &riskScore,
		PolicyReason:    strings.TrimSpace(evaluation.PolicyReason),
		DecisionReason:  decisionReason,
		DecisionMetadata: map[string]any{
			"automated":     true,
			"engine":        evaluation.Version,
			"action":        string(evaluation.Action),
			"risk_score":    evaluation.RiskScore,
			"matched_rules": compactRuleMatches(evaluation.Matches),
		},
		Metadata:  metadata,
		CreatedBy: chatGateActor,
		UpdatedBy: chatGateActor,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if status == domain.StatusApproved || status == domain.StatusBlocked {
		reviewedAt := now
		item.ReviewedAt = &reviewedAt
		item.ReviewerID = chatGateActor
	}
	setModerationDecisionMetadata(item.Metadata, status, evaluation, item.ID)
	return item
}

func chatDecisionStatus(evaluation *domain.RuleEvaluationResult) domain.QueueStatus {
	if evaluation != nil && evaluation.Passed && evaluation.Action == domain.RuleActionAllow {
		return domain.StatusApproved
	}
	if evaluation == nil {
		return domain.StatusInReview
	}
	switch evaluation.Action {
	case domain.RuleActionBlock:
		return domain.StatusBlocked
	case domain.RuleActionEscalate:
		return domain.StatusEscalated
	case domain.RuleActionReview:
		return domain.StatusInReview
	default:
		// Fail closed when an evaluator returns an inconsistent or unknown action.
		return domain.StatusInReview
	}
}

func setModerationDecisionMetadata(metadata map[string]any, status domain.QueueStatus, evaluation *domain.RuleEvaluationResult, queueItemID string) {
	if metadata == nil {
		return
	}
	moderation, _ := metadata["moderation"].(map[string]any)
	if moderation == nil {
		moderation = map[string]any{}
		metadata["moderation"] = moderation
	}
	moderation["status"] = string(status)
	moderation["approved"] = status == domain.StatusApproved
	moderation["blocked"] = status == domain.StatusBlocked
	if evaluation != nil {
		moderation["action"] = string(evaluation.Action)
		moderation["passed"] = evaluation.Passed
		moderation["engine"] = evaluation.Version
	}
	if queueItemID != "" {
		moderation["queue_item_id"] = queueItemID
	}
}

func buildApprovedChatEvent(event eventbus.Event, message domain.NormalizedChatMessage, rawPayload map[string]any, item *domain.ModerationQueueItem, now time.Time) eventbus.Event {
	payload := cloneMetadata(rawPayload)
	payload["tenant_id"] = message.TenantID
	payload["session_id"] = message.SessionID
	payload["stream_id"] = message.StreamID
	payload["platform"] = message.Platform
	payload["message"] = message.Message
	payload["normalized_text"] = message.NormalizedText
	payload["idempotency_key"] = message.IdempotencyKey
	payload["metadata"] = cloneMetadata(item.Metadata)

	return eventbus.Event{
		EventID:       approvedEventID(item),
		EventType:     domain.TopicChatMessageApproved,
		EventVersion:  domain.ChatEventVersion,
		TenantID:      message.TenantID,
		SessionID:     message.SessionID,
		CorrelationID: firstNonEmpty(event.CorrelationID, message.CorrelationID),
		OccurredAt:    now.UTC(),
		Payload:       payload,
	}
}

func decodeNormalizedChatMessage(payload any) (domain.NormalizedChatMessage, map[string]any, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return domain.NormalizedChatMessage{}, nil, err
	}
	var message domain.NormalizedChatMessage
	if err := json.Unmarshal(encoded, &message); err != nil {
		return domain.NormalizedChatMessage{}, nil, err
	}
	var rawPayload map[string]any
	if err := json.Unmarshal(encoded, &rawPayload); err != nil {
		return domain.NormalizedChatMessage{}, nil, err
	}
	if rawPayload == nil {
		return domain.NormalizedChatMessage{}, nil, errors.New("payload must be a JSON object")
	}
	return message, rawPayload, nil
}

func normalizeAndValidateChatEnvelope(event eventbus.Event, message *domain.NormalizedChatMessage) error {
	message.TenantID = strings.TrimSpace(message.TenantID)
	message.SessionID = strings.TrimSpace(firstNonEmpty(message.SessionID, message.StreamID))
	message.StreamID = strings.TrimSpace(firstNonEmpty(message.StreamID, message.SessionID))
	message.Platform = strings.ToLower(strings.TrimSpace(firstNonEmpty(message.Platform, domain.PlatformAPI)))
	if message.Message == "" {
		message.Message = message.NormalizedText
	}
	message.NormalizedText = strings.TrimSpace(firstNonEmpty(message.NormalizedText, message.Message))
	message.IdempotencyKey = strings.TrimSpace(firstNonEmpty(message.IdempotencyKey, event.EventID, message.EventID, message.PlatformMessageID, message.MessageID))
	message.PlatformMessageID = strings.TrimSpace(firstNonEmpty(message.PlatformMessageID, message.MessageID))
	message.MessageID = strings.TrimSpace(firstNonEmpty(message.MessageID, message.PlatformMessageID))

	eventTenantID := strings.TrimSpace(event.TenantID)
	if eventTenantID != "" && message.TenantID != "" && eventTenantID != message.TenantID {
		return fmt.Errorf("%w: envelope and payload tenant_id do not match", domain.ErrValidation)
	}
	if message.TenantID == "" {
		message.TenantID = eventTenantID
	}
	eventSessionID := strings.TrimSpace(event.SessionID)
	if eventSessionID != "" && message.SessionID != "" && eventSessionID != message.SessionID {
		return fmt.Errorf("%w: envelope and payload session_id do not match", domain.ErrValidation)
	}
	if message.SessionID == "" {
		message.SessionID = eventSessionID
	}
	if message.StreamID == "" {
		message.StreamID = message.SessionID
	}

	if message.TenantID == "" {
		return fmt.Errorf("%w: tenant_id is required", domain.ErrValidation)
	}
	if message.SessionID == "" {
		return fmt.Errorf("%w: session_id is required", domain.ErrValidation)
	}
	if message.Message == "" {
		return fmt.Errorf("%w: message is required", domain.ErrValidation)
	}
	if message.IdempotencyKey == "" {
		return fmt.Errorf("%w: idempotency_key or source event identity is required", domain.ErrValidation)
	}
	if !domain.IsValidPlatform(message.Platform) {
		return fmt.Errorf("%w: invalid platform %q", domain.ErrValidation, message.Platform)
	}
	return nil
}

func sameModeratedMessage(existing, candidate *domain.ModerationQueueItem) bool {
	return existing != nil && candidate != nil &&
		existing.TenantID == candidate.TenantID &&
		existing.SessionID == candidate.SessionID &&
		existing.SourceID == candidate.SourceID &&
		existing.ContentHash == candidate.ContentHash
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func stableChatKey(prefix string, values ...string) string {
	hash := sha256.New()
	for _, value := range values {
		_, _ = hash.Write([]byte(strings.TrimSpace(value)))
		_, _ = hash.Write([]byte{0})
	}
	return prefix + hex.EncodeToString(hash.Sum(nil))
}

func compactExternalID(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= 255 {
		return value
	}
	return stableChatKey("sha256:", value)
}

func approvedEventID(item *domain.ModerationQueueItem) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(strings.Join([]string{
		item.TenantID,
		item.IdempotencyKey,
		domain.TopicChatMessageApproved,
	}, "\x00"))).String()
}
