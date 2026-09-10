package usecase

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

const (
	commentRelayTokenPrefix = "lcr_"
	commentRelayIngestPath  = "/api/v1/comment-relay/messages"
)

type CommentRelayOptions struct {
	DefaultTTL         time.Duration
	MinTTL             time.Duration
	MaxTTL             time.Duration
	MaxActiveGrants    int
	RateLimitPerSecond int
	RateLimitPerMinute int
}

type CommentRelayIngestion interface {
	IngestChatMessage(context.Context, domain.ChatMessageRequest) (*domain.IngestionResult, error)
}

type CommentRelayService struct {
	repository  domain.CommentRelayGrantRepository
	rateLimiter domain.CommentRelayRateLimiter
	ingestion   CommentRelayIngestion
	options     CommentRelayOptions
	now         func() time.Time
	random      func([]byte) (int, error)
}

func NewCommentRelayService(
	repository domain.CommentRelayGrantRepository,
	rateLimiter domain.CommentRelayRateLimiter,
	ingestion CommentRelayIngestion,
	options CommentRelayOptions,
) (*CommentRelayService, error) {
	if repository == nil || rateLimiter == nil || ingestion == nil {
		return nil, fmt.Errorf("comment relay dependencies are required")
	}
	if options.DefaultTTL <= 0 {
		options.DefaultTTL = 4 * time.Hour
	}
	if options.MinTTL <= 0 {
		options.MinTTL = 15 * time.Minute
	}
	if options.MaxTTL <= 0 {
		options.MaxTTL = 12 * time.Hour
	}
	if options.MinTTL > options.DefaultTTL || options.DefaultTTL > options.MaxTTL {
		return nil, fmt.Errorf("comment relay TTL must satisfy min <= default <= max")
	}
	if options.MaxActiveGrants <= 0 {
		options.MaxActiveGrants = 3
	}
	if options.RateLimitPerSecond <= 0 {
		options.RateLimitPerSecond = 25
	}
	if options.RateLimitPerMinute <= 0 {
		options.RateLimitPerMinute = 600
	}
	return &CommentRelayService{
		repository:  repository,
		rateLimiter: rateLimiter,
		ingestion:   ingestion,
		options:     options,
		now:         func() time.Time { return time.Now().UTC() },
		random:      rand.Read,
	}, nil
}

func (s *CommentRelayService) Create(
	ctx context.Context,
	tenantID,
	sessionID,
	actorID string,
	req domain.CreateCommentRelayGrantRequest,
) (*domain.CreatedCommentRelayGrant, error) {
	tenantID = strings.TrimSpace(tenantID)
	sessionID = strings.TrimSpace(sessionID)
	actorID = strings.TrimSpace(actorID)
	label := strings.TrimSpace(req.Label)
	if tenantID == "" || uuid.Validate(sessionID) != nil || actorID == "" {
		return nil, fmt.Errorf("%w: tenant, valid session and actor are required", domain.ErrValidation)
	}
	if label == "" {
		label = "Ứng dụng bình luận trên máy tính"
	}
	if len([]rune(label)) > 120 {
		return nil, fmt.Errorf("%w: relay label is too long", domain.ErrValidation)
	}

	ttl := s.options.DefaultTTL
	if req.ExpiresInMinutes != 0 {
		ttl = time.Duration(req.ExpiresInMinutes) * time.Minute
	}
	if ttl < s.options.MinTTL || ttl > s.options.MaxTTL {
		return nil, fmt.Errorf("%w: expiry must be between %d and %d minutes", domain.ErrValidation, int(s.options.MinTTL.Minutes()), int(s.options.MaxTTL.Minutes()))
	}

	token, err := s.generateToken()
	if err != nil {
		return nil, fmt.Errorf("generate comment relay credential: %w", err)
	}
	now := s.now()
	grant, err := s.repository.CreateCommentRelayGrant(ctx, domain.CommentRelayGrant{
		ID:        uuid.NewString(),
		TenantID:  tenantID,
		SessionID: sessionID,
		Label:     label,
		CreatedBy: actorID,
		ExpiresAt: now.Add(ttl),
		CreatedAt: now,
		UpdatedAt: now,
	}, hashCommentRelayToken(token), s.options.MaxActiveGrants)
	if err != nil {
		return nil, err
	}
	return &domain.CreatedCommentRelayGrant{
		Grant:      *grant,
		Token:      token,
		IngestPath: commentRelayIngestPath,
	}, nil
}

func (s *CommentRelayService) List(ctx context.Context, tenantID, sessionID string) ([]domain.CommentRelayGrant, error) {
	tenantID = strings.TrimSpace(tenantID)
	sessionID = strings.TrimSpace(sessionID)
	if tenantID == "" || uuid.Validate(sessionID) != nil {
		return nil, fmt.Errorf("%w: tenant and valid session are required", domain.ErrValidation)
	}
	return s.repository.ListCommentRelayGrants(ctx, tenantID, sessionID)
}

func (s *CommentRelayService) Revoke(ctx context.Context, tenantID, sessionID, grantID, actorID string) error {
	tenantID = strings.TrimSpace(tenantID)
	sessionID = strings.TrimSpace(sessionID)
	grantID = strings.TrimSpace(grantID)
	actorID = strings.TrimSpace(actorID)
	if tenantID == "" || uuid.Validate(sessionID) != nil || uuid.Validate(grantID) != nil || actorID == "" {
		return fmt.Errorf("%w: tenant, valid session, valid grant and actor are required", domain.ErrValidation)
	}
	return s.repository.RevokeCommentRelayGrant(ctx, tenantID, sessionID, grantID, actorID, s.now())
}

func (s *CommentRelayService) Ingest(
	ctx context.Context,
	rawToken string,
	req domain.CommentRelayMessageRequest,
) (*domain.IngestionResult, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !validCommentRelayToken(rawToken) {
		return nil, domain.ErrCommentRelayGrantNotFound
	}
	tokenHash := hashCommentRelayToken(rawToken)
	resolved, err := s.repository.ResolveCommentRelayGrant(ctx, tokenHash, s.now())
	if err != nil {
		return nil, err
	}
	allowed, err := s.rateLimiter.Allow(ctx, resolved.GrantID+":second", s.options.RateLimitPerSecond, time.Second)
	if err != nil {
		return nil, fmt.Errorf("check comment relay second rate limit: %w", err)
	}
	if !allowed {
		return nil, domain.ErrCommentRelayRateLimited
	}
	allowed, err = s.rateLimiter.Allow(ctx, resolved.GrantID+":minute", s.options.RateLimitPerMinute, time.Minute)
	if err != nil {
		return nil, fmt.Errorf("check comment relay minute rate limit: %w", err)
	}
	if !allowed {
		return nil, domain.ErrCommentRelayRateLimited
	}

	messageID := strings.TrimSpace(req.ExternalMessageID)
	text := strings.TrimSpace(req.Text)
	if messageID == "" || len(messageID) > 255 || text == "" || len([]rune(text)) > 2000 {
		return nil, fmt.Errorf("%w: external_message_id and text are required and must be within limits", domain.ErrValidation)
	}
	if len(req.UserID) > 255 || len([]rune(req.UserName)) > 255 || len(req.Language) > 32 || len(req.Timestamp) > 64 {
		return nil, fmt.Errorf("%w: relay message metadata exceeds limits", domain.ErrValidation)
	}
	source := normalizeCommentRelaySource(req.Source)
	if source == "" {
		return nil, fmt.Errorf("%w: unsupported comment relay source", domain.ErrValidation)
	}

	return s.ingestion.IngestChatMessage(ctx, domain.ChatMessageRequest{
		IdempotencyKey:    "comment-relay:" + resolved.GrantID + ":" + messageID,
		TenantID:          resolved.TenantID,
		SessionID:         resolved.SessionID,
		Platform:          domain.PlatformAPI,
		PlatformMessageID: messageID,
		UserID:            strings.TrimSpace(req.UserID),
		UserName:          strings.TrimSpace(req.UserName),
		Text:              text,
		Language:          strings.TrimSpace(req.Language),
		Timestamp:         strings.TrimSpace(req.Timestamp),
		Metadata: map[string]any{
			"source":         source,
			"relay_grant_id": resolved.GrantID,
		},
	})
}

func (s *CommentRelayService) generateToken() (string, error) {
	randomBytes := make([]byte, 32)
	if _, err := s.random(randomBytes); err != nil {
		return "", err
	}
	return commentRelayTokenPrefix + base64.RawURLEncoding.EncodeToString(randomBytes), nil
}

func hashCommentRelayToken(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func validCommentRelayToken(token string) bool {
	if !strings.HasPrefix(token, commentRelayTokenPrefix) {
		return false
	}
	payload := strings.TrimPrefix(token, commentRelayTokenPrefix)
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	return err == nil && len(decoded) == 32
}

func normalizeCommentRelaySource(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "desktop_companion":
		return "desktop_companion"
	case "obs_companion":
		return "obs_companion"
	case "tiktok_studio_companion":
		return "tiktok_studio_companion"
	case "youtube_live_control_room":
		return "youtube_live_control_room"
	case "facebook_live_producer":
		return "facebook_live_producer"
	default:
		return ""
	}
}
