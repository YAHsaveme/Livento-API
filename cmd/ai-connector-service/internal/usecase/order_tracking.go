package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// OrderTrackingService is the "chốt qua comment" slice (LIVENTO_ORDER_TRACKING_ENABLED, default off). Built only
// when the flag is on; a nil service means the feature does not exist. Nothing here is a sale.
type OrderTrackingService struct {
	repo   domain.OrderTrackingRepository
	closer domain.OrderCloserRepository // nil when repo has no closer store (A8 routes then answer unavailable)
	logger *slog.Logger
	clock  func() time.Time
}

func NewOrderTrackingService(repo domain.OrderTrackingRepository, logger *slog.Logger) *OrderTrackingService {
	if logger == nil {
		logger = slog.Default()
	}
	closer, _ := repo.(domain.OrderCloserRepository)
	return &OrderTrackingService{repo: repo, closer: closer, logger: logger, clock: func() time.Time { return time.Now().UTC() }}
}

const (
	orderClosersDefaultLimit = 200
	orderClosersMaxLimit     = 500
)

// OrderClosersView is the GET /order-tracking/closers contract: who closed, newest first, plus counts over all
// unexpired closings (summary.hidden_rate = share of closings whose commenter the platform hid).
type OrderClosersView struct {
	Closers       []domain.OrderCloser       `json:"closers"`
	Summary       domain.OrderClosersSummary `json:"summary"`
	Truncated     bool                       `json:"truncated"`
	RetentionDays int                        `json:"retention_days"`
	ReadAt        time.Time                  `json:"read_at"`
}

func (s *OrderTrackingService) ListClosers(ctx context.Context, tenantID, sessionID string, limit int) (*OrderClosersView, error) {
	if err := validOrderIDs(tenantID, sessionID); err != nil {
		return nil, err
	}
	if s.closer == nil {
		return nil, errors.New("order closers: store not available")
	}
	if limit <= 0 {
		limit = orderClosersDefaultLimit
	}
	limit = min(limit, orderClosersMaxLimit)
	now := s.clock()
	snap, err := s.closer.ListOrderClosers(ctx, tenantID, sessionID, limit, now)
	if err != nil {
		return nil, err
	}
	for i := range snap.Closers {
		c := &snap.Closers[i]
		// Best-effort "try open" link: an app-scoped id usually does not resolve on facebook.com.
		if strings.EqualFold(c.Platform, "facebook") && c.AuthorID != nil {
			profile := "https://www.facebook.com/" + *c.AuthorID
			c.ProfileURL = &profile
		}
	}
	return &OrderClosersView{Closers: snap.Closers, Summary: snap.Summary, Truncated: snap.Summary.Closings > len(snap.Closers),
		RetentionDays: 90, ReadAt: now}, nil
}

// DeleteClosers erases the session's closer identities on request (authorID "" = all of them).
func (s *OrderTrackingService) DeleteClosers(ctx context.Context, tenantID, sessionID, authorID string) (int64, error) {
	if err := validOrderIDs(tenantID, sessionID); err != nil {
		return 0, err
	}
	if s.closer == nil {
		return 0, errors.New("order closers: store not available")
	}
	return s.closer.DeleteOrderClosers(ctx, tenantID, sessionID, strings.TrimSpace(authorID))
}

const (
	orderHiddenAuthorPrefix = "facebook-hidden:"
	// Set by platform-connector-service's Facebook comment collector from Graph `permalink_url`.
	orderCommentURLMetadataKey = "facebook_comment_permalink_url"
	// Set by the same collector from Graph `live_broadcast_timestamp`: seconds from the start of the Facebook video.
	orderVideoOffsetMetadataKey = "facebook_live_offset_seconds"
	// Same 48 h bound as migration 000120's check.
	orderVideoOffsetMaxSeconds = 48 * 60 * 60
)

// metadataSeconds reads a whole number of seconds in [0, 48 h]; anything else (absent, negative, fractional, text) is
// nil so a bad value never blocks counting the order.
func metadataSeconds(metadata map[string]any, key string) *int {
	value, ok := metadataValue(metadata, key)
	if !ok {
		return nil
	}
	var seconds int
	switch v := value.(type) {
	case float64: // JSON numbers decode as float64
		if v != float64(int(v)) {
			return nil
		}
		seconds = int(v)
	case int:
		seconds = v
	case int64:
		seconds = int(v)
	default:
		return nil
	}
	if seconds < 0 || seconds > orderVideoOffsetMaxSeconds {
		return nil
	}
	return &seconds
}

// TrackComment runs on an approved comment after provenance/moderation and before Q&A. It never decides whether
// the comment reaches Q&A; an error means the store failed and the event must be redelivered (retryable).
func (s *OrderTrackingService) TrackComment(ctx context.Context, message domain.NormalizedChatMessage, accountID string) error {
	if s == nil || !strings.Contains(normalizeOrderText(message.Message), "chot") {
		return nil
	}
	if _, err := uuid.Parse(message.TenantID); err != nil {
		return nil
	}
	if _, err := uuid.Parse(message.SessionID); err != nil {
		return nil
	}
	sourceID := firstNonEmpty(message.PlatformMessageID, message.MessageID, message.IdempotencyKey)
	if sourceID == "" {
		return nil // no stable source key: cannot dedupe, so never counted
	}
	cfg, err := s.repo.LoadOrderIngestConfig(ctx, message.TenantID, message.SessionID)
	if err != nil {
		return err
	}
	if !cfg.Enabled || len(cfg.Codes) == 0 {
		return nil
	}
	codes := make(map[string]bool, len(cfg.Codes))
	ids := make(map[string]string, len(cfg.Codes))
	for _, c := range cfg.Codes {
		codes[c.Code], ids[c.Code] = c.Accepting, c.ID
	}
	parsed := ParseOrderComment(message.Message, codes)
	if !parsed.Considered {
		return nil
	}
	author := strings.TrimSpace(message.UserID)
	hidden := author == "" || strings.HasPrefix(author, orderHiddenAuthorPrefix) || metadataBool(message.Metadata, "facebook_author_hidden")
	outcome, err := s.repo.RecordOrderIntent(ctx, domain.OrderIntentRecord{
		TenantID:    message.TenantID,
		SessionID:   message.SessionID,
		SourceHash:  domain.OrderSourceHash(message.TenantID, message.SessionID, message.Platform+":"+sourceID),
		Status:      parsed.Status,
		CodeID:      ids[parsed.Code],
		Quantity:    parsed.Quantity,
		Reason:      parsed.Reason,
		Hidden:      hidden,
		Platform:    message.Platform,
		AccountID:   accountID,
		AuthorID:    author,
		OccurredAt:  message.ReceivedAt,
		AuthorName:  message.UserName,
		CommentURL:  metadataString(message.Metadata, orderCommentURLMetadataKey),
		CommentText: message.Message,

		VideoOffsetSeconds: metadataSeconds(message.Metadata, orderVideoOffsetMetadataKey),
	})
	if err != nil {
		return err
	}
	if outcome.CloserErr != nil {
		// The count is already recorded; only who closed is missing. Not retryable, never fails the event.
		s.logger.Warn("order closer identity not stored", "tenant_id", message.TenantID, "session_id", message.SessionID, "error", outcome.CloserErr)
	}
	// Privacy: no text, name or author id in the log either.
	s.logger.Info("order intent processed", "tenant_id", message.TenantID, "session_id", message.SessionID,
		"status", outcome.Status, "duplicate", outcome.Duplicate, "conflict", outcome.Conflict, "skipped", outcome.Skipped, "reason", parsed.Reason)
	return nil
}

func validOrderIDs(tenantID, sessionID string) error {
	if _, err := uuid.Parse(tenantID); err != nil {
		return domain.ErrOrderTrackingSessionNotFound
	}
	if _, err := uuid.Parse(sessionID); err != nil {
		return domain.ErrOrderTrackingSessionNotFound
	}
	return nil
}

func (s *OrderTrackingService) GetSettings(ctx context.Context, tenantID, sessionID string) (domain.OrderSettingsView, error) {
	if err := validOrderIDs(tenantID, sessionID); err != nil {
		return domain.OrderSettingsView{}, err
	}
	return s.repo.GetOrderSettings(ctx, tenantID, sessionID, s.clock())
}

// isReservedOrderWord refuses codes the parser reads as a word ("chốt ĐƠN", "KO", "TEST" ...).
func isReservedOrderWord(code string) bool {
	w := strings.ToLower(code)
	switch w {
	case "chot", "don", "ma", "vd", "vi", "du", "huy", "doi", "test", "thu", "dua", "sao", "nhieu", "may", "dau", "the", "nao", "cho":
		return true
	}
	return orderNegations[w] || orderNotOrderAfterChot[w] || orderPronouns[w] || orderChangeTargets[w] ||
		skipOrderGreeting([]string{w}) > 0 || w == "chao" || w == "oi" || w == "admin" || w == "chi"
}

func (s *OrderTrackingService) PutSettings(ctx context.Context, tenantID, sessionID string, in domain.OrderSettingsInput) (domain.OrderSettingsView, error) {
	if err := validOrderIDs(tenantID, sessionID); err != nil {
		return domain.OrderSettingsView{}, err
	}
	invalid := func(format string, args ...any) (domain.OrderSettingsView, error) {
		return domain.OrderSettingsView{}, fmt.Errorf("%w: "+format, append([]any{domain.ErrOrderTrackingValidation}, args...)...)
	}
	if len(in.Codes) > 50 {
		return invalid("Tối đa 50 mã chốt cho một phiên.")
	}
	seen := map[string]bool{}
	for i := range in.Codes {
		c := &in.Codes[i]
		c.Code = strings.ToUpper(strings.TrimSpace(c.Code))
		c.SessionProductID, c.ProductID = strings.TrimSpace(c.SessionProductID), strings.TrimSpace(c.ProductID)
		if !orderCodeShape.MatchString(c.Code) {
			return invalid("Mã chốt phải dài 2-8 ký tự, bắt đầu bằng chữ cái, chỉ gồm chữ và số không dấu (ví dụ A01).")
		}
		if isReservedOrderWord(c.Code) {
			return invalid("Mã %s trùng với từ thường gặp trong bình luận, hãy chọn mã khác (ví dụ A01).", c.Code)
		}
		if c.SessionProductID == "" && c.ProductID == "" {
			return invalid("Hãy chọn sản phẩm cho mỗi mã chốt.")
		}
		for _, id := range []string{c.SessionProductID, c.ProductID} {
			if _, err := uuid.Parse(id); id != "" && err != nil {
				return invalid("Sản phẩm không thuộc phiên live này.")
			}
		}
		if seen[c.Code] {
			return invalid("Mã chốt %s bị trùng.", c.Code)
		}
		seen[c.Code] = true
	}
	if in.Enabled && len(in.Codes) == 0 {
		return invalid("Hãy đặt ít nhất một mã chốt trước khi bật.")
	}
	return s.repo.PutOrderSettings(ctx, tenantID, sessionID, in, s.clock())
}

type OrderTrackingCodeView struct {
	Code        string `json:"code"`
	ProductName string `json:"product_name"`
	People      *int   `json:"people,omitempty"`
	Comments    *int   `json:"comments,omitempty"`
	Quantity    int    `json:"quantity"`
	NeedsInfo   int    `json:"needs_info"`
	NeedsReview int    `json:"needs_review"`
	Accepting   bool   `json:"accepting"`
}

type OrderTrackingCoverage struct {
	State             string     `json:"state"`
	TrackingStartedAt *time.Time `json:"tracking_started_at"`
	LastRecordedAt    *time.Time `json:"last_recorded_at"`
	ExpiresAt         *time.Time `json:"expires_at"`
}

// OrderTrackingView is the GET /order-tracking contract (023-prep/ORDER_TRACKING_API_CONTRACT_2026-11-01.md).
type OrderTrackingView struct {
	Enabled          bool                    `json:"enabled"`
	CountMode        string                  `json:"count_mode"`
	PrimaryCount     int                     `json:"primary_count"`
	PrimaryLabel     string                  `json:"primary_label"`
	QuantityTotal    int                     `json:"quantity_total"`
	NeedsInfoTotal   int                     `json:"needs_info_total"`
	NeedsReviewTotal int                     `json:"needs_review_total"`
	PerCode          []OrderTrackingCodeView `json:"per_code"`
	Coverage         OrderTrackingCoverage   `json:"coverage"`
	Watermark        int64                   `json:"watermark"`
	ReadAt           time.Time               `json:"read_at"`
}

func (s *OrderTrackingService) Read(ctx context.Context, tenantID, sessionID string) (*OrderTrackingView, error) {
	if err := validOrderIDs(tenantID, sessionID); err != nil {
		return nil, err
	}
	now := s.clock()
	snap, err := s.repo.ReadOrderTracking(ctx, tenantID, sessionID, now)
	if err != nil {
		return nil, err
	}
	return buildOrderTrackingView(snap, now), nil
}

func buildOrderTrackingView(snap domain.OrderTrackingSnapshot, now time.Time) *OrderTrackingView {
	// One hidden author anywhere in the session and "people" can no longer be stated honestly.
	comments := snap.Session.HiddenComments > 0
	view := &OrderTrackingView{
		Enabled:          snap.Enabled,
		CountMode:        "people",
		PrimaryCount:     snap.Session.KnownPeople,
		PrimaryLabel:     "người chốt",
		QuantityTotal:    snap.Session.RecordedQuantity,
		NeedsInfoTotal:   snap.Session.NeedsInfo,
		NeedsReviewTotal: snap.Session.NeedsReview,
		PerCode:          make([]OrderTrackingCodeView, 0, len(snap.PerCode)),
		Watermark:        snap.Watermark,
		ReadAt:           snap.ReadAt,
		Coverage: OrderTrackingCoverage{
			TrackingStartedAt: snap.TrackingStartedAt, LastRecordedAt: snap.LastRecordedAt, ExpiresAt: snap.ExpiresAt,
		},
	}
	if comments {
		view.CountMode, view.PrimaryCount, view.PrimaryLabel = "comments", snap.Session.RecordedComments, "lượt chốt"
	}
	for _, row := range snap.PerCode {
		item := OrderTrackingCodeView{
			Code: row.Code, ProductName: row.ProductName, Quantity: row.RecordedQuantity,
			NeedsInfo: row.NeedsInfo, NeedsReview: row.NeedsReview, Accepting: row.Accepting,
		}
		if comments {
			n := row.RecordedComments
			item.Comments = &n
		} else {
			n := row.KnownPeople
			item.People = &n
		}
		view.PerCode = append(view.PerCode, item)
	}
	switch {
	case !snap.Configured || snap.TrackingStartedAt == nil:
		view.Coverage.State = "not_started"
	case !snap.Enabled:
		view.Coverage.State = "paused"
	case snap.SessionEndedAt == nil:
		view.Coverage.State = "live"
	case now.Before(snap.SessionEndedAt.Add(24 * time.Hour)):
		view.Coverage.State = "draining"
	default:
		view.Coverage.State = "complete"
	}
	return view
}
