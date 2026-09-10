package domain

import (
	"context"
	"errors"
	"time"
)

const (
	PlatformTikTok    = "tiktok"
	PlatformFacebook  = "facebook"
	PlatformYouTube   = "youtube"
	PlatformInstagram = "instagram"
	PlatformTwitch    = "twitch"
	PlatformShopee    = "shopee"
	PlatformLazada    = "lazada"
	PlatformZalo      = "zalo"
	PlatformX         = "x"
	PlatformLinkedIn  = "linkedin"
	PlatformKick      = "kick"
	PlatformAPI       = "api"
	PlatformSimulator = "simulator"
	PlatformCustom    = "custom"
)

type QueueSourceType string

const (
	SourceTypeChatMessage     QueueSourceType = "chat_message"
	SourceTypeAIOutput        QueueSourceType = "ai_output"
	SourceTypePlatformWebhook QueueSourceType = "platform_webhook"
	SourceTypeOperatorReport  QueueSourceType = "operator_report"
	SourceTypeSystemPolicy    QueueSourceType = "system_policy"
)

type QueueSubjectType string

const (
	SubjectTypeComment      QueueSubjectType = "comment"
	SubjectTypeReply        QueueSubjectType = "reply"
	SubjectTypeScript       QueueSubjectType = "script"
	SubjectTypeProductClaim QueueSubjectType = "product_claim"
	SubjectTypeUser         QueueSubjectType = "user"
	SubjectTypeStream       QueueSubjectType = "stream"
	SubjectTypeOther        QueueSubjectType = "other"
)

type QueueSeverity string

const (
	SeverityLow      QueueSeverity = "low"
	SeverityMedium   QueueSeverity = "medium"
	SeverityHigh     QueueSeverity = "high"
	SeverityCritical QueueSeverity = "critical"
)

type QueueStatus string

const (
	StatusPending   QueueStatus = "pending"
	StatusInReview  QueueStatus = "in_review"
	StatusApproved  QueueStatus = "approved"
	StatusRejected  QueueStatus = "rejected"
	StatusBlocked   QueueStatus = "blocked"
	StatusEscalated QueueStatus = "escalated"
	StatusResolved  QueueStatus = "resolved"
	StatusCancelled QueueStatus = "cancelled"
)

type DecisionAction string

const (
	DecisionApprove  DecisionAction = "approve"
	DecisionReject   DecisionAction = "reject"
	DecisionBlock    DecisionAction = "block"
	DecisionEscalate DecisionAction = "escalate"
	DecisionResolve  DecisionAction = "resolve"
	DecisionCancel   DecisionAction = "cancel"
)

type RuleAction string

const (
	RuleActionAllow    RuleAction = "allow"
	RuleActionReview   RuleAction = "review"
	RuleActionBlock    RuleAction = "block"
	RuleActionEscalate RuleAction = "escalate"
)

type QueueEventType string

const (
	EventCreated  QueueEventType = "created"
	EventUpdated  QueueEventType = "updated"
	EventAssigned QueueEventType = "assigned"
	EventDecision QueueEventType = "decision"
	EventDeleted  QueueEventType = "deleted"
)

var (
	ErrQueueItemNotFound = errors.New("moderation queue item not found")
	ErrValidation        = errors.New("validation error")
	ErrPermissionDenied  = errors.New("permission denied")
	ErrDuplicateItem     = errors.New("moderation queue item already exists")
	ErrTerminalStatus    = errors.New("moderation queue item is terminal")
)

type ModerationQueueItem struct {
	ID               string           `json:"id"`
	TenantID         string           `json:"tenant_id"`
	SessionID        string           `json:"session_id,omitempty"`
	Platform         string           `json:"platform"`
	SourceType       QueueSourceType  `json:"source_type"`
	SourceID         string           `json:"source_id,omitempty"`
	ExternalEventID  string           `json:"external_event_id,omitempty"`
	IdempotencyKey   string           `json:"idempotency_key,omitempty"`
	SubjectType      QueueSubjectType `json:"subject_type"`
	SubjectID        string           `json:"subject_id,omitempty"`
	AuthorID         string           `json:"author_id,omitempty"`
	AuthorUsername   string           `json:"author_username,omitempty"`
	ContentText      string           `json:"content_text"`
	ContentLanguage  string           `json:"content_language,omitempty"`
	ContentHash      string           `json:"content_hash"`
	Categories       []string         `json:"categories,omitempty"`
	Severity         QueueSeverity    `json:"severity"`
	Priority         int              `json:"priority"`
	Status           QueueStatus      `json:"status"`
	RiskScore        *float64         `json:"risk_score,omitempty"`
	PolicyReason     string           `json:"policy_reason,omitempty"`
	ReviewerID       string           `json:"reviewer_id,omitempty"`
	DecisionReason   string           `json:"decision_reason,omitempty"`
	DecisionMetadata map[string]any   `json:"decision_metadata,omitempty"`
	Metadata         map[string]any   `json:"metadata,omitempty"`
	DueAt            *time.Time       `json:"due_at,omitempty"`
	ReviewedAt       *time.Time       `json:"reviewed_at,omitempty"`
	CreatedBy        string           `json:"created_by,omitempty"`
	UpdatedBy        string           `json:"updated_by,omitempty"`
	DeletedBy        string           `json:"deleted_by,omitempty"`
	CreatedAt        time.Time        `json:"created_at"`
	UpdatedAt        time.Time        `json:"updated_at"`
	DeletedAt        *time.Time       `json:"deleted_at,omitempty"`
}

type QueueEvent struct {
	ID         string         `json:"id"`
	TenantID   string         `json:"tenant_id"`
	ItemID     string         `json:"item_id"`
	EventType  QueueEventType `json:"event_type"`
	FromStatus QueueStatus    `json:"from_status,omitempty"`
	ToStatus   QueueStatus    `json:"to_status,omitempty"`
	ActorID    string         `json:"actor_id,omitempty"`
	Reason     string         `json:"reason,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	OccurredAt time.Time      `json:"occurred_at"`
}

type CreateQueueItemRequest struct {
	SessionID       string           `json:"session_id,omitempty"`
	Platform        string           `json:"platform,omitempty"`
	SourceType      QueueSourceType  `json:"source_type"`
	SourceID        string           `json:"source_id,omitempty"`
	ExternalEventID string           `json:"external_event_id,omitempty"`
	IdempotencyKey  string           `json:"idempotency_key,omitempty"`
	SubjectType     QueueSubjectType `json:"subject_type"`
	SubjectID       string           `json:"subject_id,omitempty"`
	AuthorID        string           `json:"author_id,omitempty"`
	AuthorUsername  string           `json:"author_username,omitempty"`
	ContentText     string           `json:"content_text"`
	ContentLanguage string           `json:"content_language,omitempty"`
	Categories      []string         `json:"categories,omitempty"`
	Severity        QueueSeverity    `json:"severity,omitempty"`
	Priority        int              `json:"priority,omitempty"`
	Status          QueueStatus      `json:"status,omitempty"`
	RiskScore       *float64         `json:"risk_score,omitempty"`
	PolicyReason    string           `json:"policy_reason,omitempty"`
	ReviewerID      string           `json:"reviewer_id,omitempty"`
	Metadata        map[string]any   `json:"metadata,omitempty"`
	DueAt           *time.Time       `json:"due_at,omitempty"`
}

type EvaluateContentRequest struct {
	Platform        string           `json:"platform,omitempty"`
	SourceType      QueueSourceType  `json:"source_type"`
	SubjectType     QueueSubjectType `json:"subject_type"`
	ContentText     string           `json:"content_text"`
	ContentLanguage string           `json:"content_language,omitempty"`
	Metadata        map[string]any   `json:"metadata,omitempty"`
}

type RuleMatch struct {
	RuleID    string         `json:"rule_id"`
	RuleName  string         `json:"rule_name"`
	Action    RuleAction     `json:"action"`
	Category  string         `json:"category"`
	Severity  QueueSeverity  `json:"severity"`
	RiskScore float64        `json:"risk_score"`
	Priority  int            `json:"priority"`
	MatchType string         `json:"match_type"`
	Keyword   string         `json:"keyword,omitempty"`
	Excerpt   string         `json:"excerpt,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

type RuleEvaluationResult struct {
	Version      string        `json:"version"`
	Action       RuleAction    `json:"action"`
	Status       QueueStatus   `json:"status,omitempty"`
	Severity     QueueSeverity `json:"severity"`
	Priority     int           `json:"priority"`
	RiskScore    float64       `json:"risk_score"`
	Categories   []string      `json:"categories,omitempty"`
	PolicyReason string        `json:"policy_reason,omitempty"`
	Matches      []RuleMatch   `json:"matches,omitempty"`
	Passed       bool          `json:"passed"`
}

type UpdateQueueItemRequest struct {
	Categories       []string       `json:"categories,omitempty"`
	Severity         *QueueSeverity `json:"severity,omitempty"`
	Priority         *int           `json:"priority,omitempty"`
	Status           *QueueStatus   `json:"status,omitempty"`
	RiskScore        *float64       `json:"risk_score,omitempty"`
	PolicyReason     *string        `json:"policy_reason,omitempty"`
	ReviewerID       *string        `json:"reviewer_id,omitempty"`
	DecisionReason   *string        `json:"decision_reason,omitempty"`
	DecisionMetadata map[string]any `json:"decision_metadata,omitempty"`
	Metadata         map[string]any `json:"metadata,omitempty"`
	DueAt            *time.Time     `json:"due_at,omitempty"`
}

type DecideQueueItemRequest struct {
	Action           DecisionAction `json:"action"`
	Reason           string         `json:"reason,omitempty"`
	ReviewerID       string         `json:"reviewer_id,omitempty"`
	DecisionMetadata map[string]any `json:"decision_metadata,omitempty"`
}

type DeleteQueueItemRequest struct {
	Reason   string         `json:"reason,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

type ListQueueItemsFilter struct {
	TenantID       string
	SessionID      string
	Status         QueueStatus
	Severity       QueueSeverity
	SourceType     QueueSourceType
	Platform       string
	ReviewerID     string
	Search         string
	IncludeDeleted bool
	Limit          int
	Offset         int
}

type ListQueueItemsResult struct {
	Items  []*ModerationQueueItem `json:"items"`
	Limit  int                    `json:"limit"`
	Offset int                    `json:"offset"`
}

type QueueRepository interface {
	Create(ctx context.Context, item *ModerationQueueItem, event *QueueEvent) error
	Get(ctx context.Context, tenantID, itemID string, includeDeleted bool) (*ModerationQueueItem, error)
	GetByIdempotencyKey(ctx context.Context, tenantID, idempotencyKey string) (*ModerationQueueItem, error)
	GetBySource(ctx context.Context, tenantID string, sourceType QueueSourceType, sourceID string) (*ModerationQueueItem, error)
	List(ctx context.Context, filter ListQueueItemsFilter) ([]*ModerationQueueItem, error)
	Update(ctx context.Context, item *ModerationQueueItem, event *QueueEvent) error
	SoftDelete(ctx context.Context, tenantID, itemID, actorID string, now time.Time, event *QueueEvent) error
	ListEvents(ctx context.Context, tenantID, itemID string, limit, offset int) ([]*QueueEvent, error)
}

type TenantAccessRepository interface {
	GetRole(ctx context.Context, tenantID, userID string) (string, error)
}

type QueueUsecase interface {
	Create(ctx context.Context, tenantID, actorID string, req CreateQueueItemRequest) (*ModerationQueueItem, error)
	Evaluate(ctx context.Context, tenantID, actorID string, req EvaluateContentRequest) (*RuleEvaluationResult, error)
	Get(ctx context.Context, tenantID, actorID, itemID string) (*ModerationQueueItem, error)
	List(ctx context.Context, actorID string, filter ListQueueItemsFilter) (*ListQueueItemsResult, error)
	Update(ctx context.Context, tenantID, actorID, itemID string, req UpdateQueueItemRequest) (*ModerationQueueItem, error)
	Decide(ctx context.Context, tenantID, actorID, itemID string, req DecideQueueItemRequest) (*ModerationQueueItem, error)
	Delete(ctx context.Context, tenantID, actorID, itemID string, req DeleteQueueItemRequest) error
	ListEvents(ctx context.Context, tenantID, actorID, itemID string, limit, offset int) ([]*QueueEvent, error)
}

func (s QueueStatus) Terminal() bool {
	switch s {
	case StatusApproved, StatusRejected, StatusBlocked, StatusResolved, StatusCancelled:
		return true
	default:
		return false
	}
}

func (s QueueStatus) Valid() bool {
	switch s {
	case StatusPending, StatusInReview, StatusApproved, StatusRejected, StatusBlocked, StatusEscalated, StatusResolved, StatusCancelled:
		return true
	default:
		return false
	}
}

func (s QueueSourceType) Valid() bool {
	switch s {
	case SourceTypeChatMessage, SourceTypeAIOutput, SourceTypePlatformWebhook, SourceTypeOperatorReport, SourceTypeSystemPolicy:
		return true
	default:
		return false
	}
}

func (s QueueSubjectType) Valid() bool {
	switch s {
	case SubjectTypeComment, SubjectTypeReply, SubjectTypeScript, SubjectTypeProductClaim, SubjectTypeUser, SubjectTypeStream, SubjectTypeOther:
		return true
	default:
		return false
	}
}

func (s QueueSeverity) Valid() bool {
	switch s {
	case SeverityLow, SeverityMedium, SeverityHigh, SeverityCritical:
		return true
	default:
		return false
	}
}

func IsValidPlatform(platform string) bool {
	switch platform {
	case PlatformTikTok,
		PlatformFacebook,
		PlatformYouTube,
		PlatformInstagram,
		PlatformTwitch,
		PlatformShopee,
		PlatformLazada,
		PlatformZalo,
		PlatformX,
		PlatformLinkedIn,
		PlatformKick,
		PlatformAPI,
		PlatformSimulator,
		PlatformCustom:
		return true
	default:
		return false
	}
}
