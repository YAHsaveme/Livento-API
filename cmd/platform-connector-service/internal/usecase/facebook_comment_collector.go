package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/facebookapi"
)

type FacebookLiveAPI interface {
	ListLiveVideoComments(ctx context.Context, accessToken, liveVideoID, afterCursor string) (*facebookapi.LiveVideoCommentPage, error)
}

type FacebookCommentAccessProvider interface {
	EvaluateFacebookCommentAccess(ctx context.Context, tenantID, connectionID string) (*domain.FacebookCommentAccess, error)
}

// FencedFacebookChatIngestor is deliberately narrower than CanonicalChatIngestor:
// Graph polling may persist a provider comment only while its binding claim is
// still current. This protects durable intake as well as cursor advancement.
type FencedFacebookChatIngestor interface {
	IngestFacebookChatMessage(ctx context.Context, req domain.ChatMessageRequest, fence domain.FacebookCommentIntakeFence) (*domain.IngestionResult, error)
}

type FacebookCommentCollectorOptions struct {
	Enabled             bool
	WorkerID            string
	ScanInterval        time.Duration
	LeaseDuration       time.Duration
	RefreshBefore       time.Duration
	InitialHistoryGrace time.Duration
	MinBackoff          time.Duration
	MaxBackoff          time.Duration
	BindingScanLimit    int
	BatchSize           int
}

type FacebookCommentCollector struct {
	repository     domain.LiveCommentBindingRepository
	tokenProvider  PlatformAccessTokenProvider
	accessProvider FacebookCommentAccessProvider
	api            FacebookLiveAPI
	ingestor       CanonicalChatIngestor
	logger         *slog.Logger
	options        FacebookCommentCollectorOptions
	clock          Clock

	mu               sync.RWMutex
	running          bool
	lastCycleAt      time.Time
	lastCycleSuccess time.Time
	lastCycleError   error
}

func NewFacebookCommentCollector(
	repository domain.LiveCommentBindingRepository,
	tokenProvider PlatformAccessTokenProvider,
	accessProvider FacebookCommentAccessProvider,
	api FacebookLiveAPI,
	ingestor CanonicalChatIngestor,
	logger *slog.Logger,
	options FacebookCommentCollectorOptions,
	clock Clock,
) *FacebookCommentCollector {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if clock == nil {
		clock = realClock{}
	}
	return &FacebookCommentCollector{
		repository:     repository,
		tokenProvider:  tokenProvider,
		accessProvider: accessProvider,
		api:            api,
		ingestor:       ingestor,
		logger:         logger,
		options:        normalizeFacebookCollectorOptions(options),
		clock:          clock,
	}
}

func (c *FacebookCommentCollector) Run(ctx context.Context) error {
	if !c.options.Enabled {
		return nil
	}
	if c.repository == nil || c.tokenProvider == nil || c.accessProvider == nil || c.api == nil || c.ingestor == nil {
		return errors.New("Facebook comment collector dependencies are incomplete")
	}
	c.setRunning(true)
	defer c.setRunning(false)

	c.runAndRecordCycle(ctx)
	ticker := time.NewTicker(c.options.ScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			c.runAndRecordCycle(ctx)
		}
	}
}

func (c *FacebookCommentCollector) Ready() error {
	if !c.options.Enabled {
		return nil
	}
	c.mu.RLock()
	running := c.running
	lastCycle := c.lastCycleAt
	lastSuccess := c.lastCycleSuccess
	lastErr := c.lastCycleError
	c.mu.RUnlock()
	if !running {
		return errors.New("Facebook comment collector is not running")
	}
	if lastCycle.IsZero() {
		return errors.New("Facebook comment collector is initializing")
	}
	if lastErr == nil && !lastSuccess.IsZero() {
		return nil
	}
	staleAfter := maxDuration(3*c.options.ScanInterval, time.Minute)
	if lastSuccess.IsZero() || c.clock.Now().UTC().Sub(lastSuccess) > staleAfter {
		return fmt.Errorf("Facebook comment collector database sweep is unhealthy: %w", lastErr)
	}
	return nil
}

func (c *FacebookCommentCollector) runAndRecordCycle(ctx context.Context) {
	err := c.runCycle(ctx)
	now := c.clock.Now().UTC()
	c.mu.Lock()
	c.lastCycleAt = now
	c.lastCycleError = err
	if err == nil {
		c.lastCycleSuccess = now
	}
	c.mu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) {
		c.logger.Error("Facebook comment collector sweep failed", "error_type", collectorErrorCode(err))
	}
}

func (c *FacebookCommentCollector) runCycle(ctx context.Context) error {
	now := c.clock.Now().UTC()
	boundAt := now.Add(-c.options.InitialHistoryGrace)
	if _, err := c.repository.EnsureEligibleFacebookBindings(ctx, now, boundAt, c.options.BindingScanLimit); err != nil {
		return fmt.Errorf("ensure Facebook comment bindings: %w", err)
	}
	for processed := 0; processed < c.options.BatchSize; processed++ {
		claimNow := c.clock.Now().UTC()
		binding, claimToken, err := c.repository.ClaimFacebookDue(ctx, c.options.WorkerID, claimNow, claimNow.Add(c.options.LeaseDuration))
		if err != nil {
			return fmt.Errorf("claim Facebook comment binding: %w", err)
		}
		if binding == nil {
			return nil
		}
		c.processClaim(ctx, binding, claimToken)
	}
	return nil
}

func (c *FacebookCommentCollector) processClaim(ctx context.Context, binding *domain.LiveCommentBinding, claimToken string) {
	access, err := c.accessProvider.EvaluateFacebookCommentAccess(ctx, binding.TenantID, binding.PlatformConnectionID)
	if err != nil || access == nil || !access.Allowed {
		reason := "facebook_access_denied"
		if access != nil && strings.TrimSpace(access.BlockedReason) != "" {
			reason = access.BlockedReason
		}
		_ = c.repository.MarkAuthRequired(ctx, binding.ID, claimToken, reason, c.clock.Now().UTC())
		return
	}
	accessToken, err := c.tokenProvider.EnsureAccessToken(
		ctx,
		binding.TenantID,
		domain.PlatformFacebook,
		binding.PlatformConnectionID,
		c.options.RefreshBefore,
	)
	if err != nil {
		if errors.Is(err, domain.ErrPlatformAuthorizationRequired) || errors.Is(err, domain.ErrConnectionNotFound) {
			_ = c.repository.MarkAuthRequired(ctx, binding.ID, claimToken, "authorization_required", c.clock.Now().UTC())
			return
		}
		c.backoffClaim(ctx, binding, claimToken, "token_provider_error", 0)
		return
	}

	liveVideoID := strings.TrimSpace(binding.ExternalLiveID)
	if liveVideoID == "" {
		_ = c.repository.MarkEnded(ctx, binding.ID, claimToken, "facebook_live_id_missing", c.clock.Now().UTC())
		return
	}
	page, err := c.api.ListLiveVideoComments(ctx, accessToken, liveVideoID, binding.PageCursor)
	if err != nil {
		c.handleProviderFailure(ctx, binding, claimToken, err)
		return
	}
	if page == nil {
		c.backoffClaim(ctx, binding, claimToken, "facebook_comments_empty_response", 0)
		return
	}
	fencedIngestor, ok := c.ingestor.(FencedFacebookChatIngestor)
	if !ok {
		c.backoffClaim(ctx, binding, claimToken, "facebook_fenced_ingestor_required", 0)
		return
	}
	fence := facebookCommentFence(binding, claimToken)
	for _, comment := range page.Comments {
		if !facebookCommentHasValidCreatedTime(comment) {
			if err := c.repository.QuarantineFacebookComment(ctx, fence, facebookCommentQuarantine(comment), c.clock.Now().UTC()); err != nil {
				if errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
					return
				}
				c.backoffClaim(ctx, binding, claimToken, "facebook_comment_quarantine_failed", 0)
				return
			}
			continue
		}
		if !facebookCommentEligible(comment, binding.BoundAt) {
			continue
		}
		if _, err := fencedIngestor.IngestFacebookChatMessage(ctx, facebookChatRequest(binding, comment), fence); err != nil {
			if errors.Is(err, domain.ErrLiveCommentBindingClaimLost) {
				return
			}
			if errors.Is(err, domain.ErrCommentSessionNotFound) {
				_ = c.repository.MarkEnded(ctx, binding.ID, claimToken, "session_not_found", c.clock.Now().UTC())
				return
			}
			if reason := facebookNonRetryableIngestReason(err); reason != "" {
				// Retrying cannot fix this comment; quarantine it so the
				// cursor still advances past it.
				if qerr := c.repository.QuarantineFacebookComment(ctx, fence, facebookBoundedQuarantine(comment, reason), c.clock.Now().UTC()); qerr != nil {
					if errors.Is(qerr, domain.ErrLiveCommentBindingClaimLost) {
						return
					}
					c.backoffClaim(ctx, binding, claimToken, "facebook_comment_quarantine_failed", 0)
					return
				}
				continue
			}
			c.backoffClaim(ctx, binding, claimToken, "canonical_ingestion_failed", 0)
			return
		}
	}
	nextCursor := strings.TrimSpace(page.AfterCursor)
	if nextCursor == "" {
		nextCursor = binding.PageCursor
	}
	if err := c.repository.CompleteFacebookPoll(ctx, binding.ID, claimToken, nextCursor, page.PollingInterval, c.clock.Now().UTC()); err != nil {
		c.logger.Warn("Facebook comment cursor claim was lost", "tenant_id", binding.TenantID, "session_id", binding.SessionID)
	}
}

func (c *FacebookCommentCollector) handleProviderFailure(
	ctx context.Context,
	binding *domain.LiveCommentBinding,
	claimToken string,
	err error,
) {
	var apiErr *facebookapi.APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden ||
			apiErr.Code == 190 || apiErr.Code == 10 || apiErr.Code == 200 {
			_ = c.repository.MarkAuthRequired(ctx, binding.ID, claimToken, "authorization_required", c.clock.Now().UTC())
			return
		}
		c.backoffClaim(ctx, binding, claimToken, fmt.Sprintf("facebook_graph_%d", apiErr.Code), apiErr.RetryAfter)
		return
	}
	c.backoffClaim(ctx, binding, claimToken, "facebook_comments_poll_failed", 0)
}

func (c *FacebookCommentCollector) backoffClaim(
	ctx context.Context,
	binding *domain.LiveCommentBinding,
	claimToken,
	errorCode string,
	retryAfter time.Duration,
) {
	delay := retryAfter
	if delay <= 0 {
		delay = exponentialCollectorBackoff(binding.ConsecutiveFailures, c.options.MinBackoff, c.options.MaxBackoff)
	}
	if delay > c.options.MaxBackoff {
		delay = c.options.MaxBackoff
	}
	_ = c.repository.MarkBackoff(ctx, binding.ID, claimToken, collectorErrorCodeValue(errorCode), c.clock.Now().UTC().Add(delay))
}

func facebookCommentEligible(comment facebookapi.LiveVideoComment, boundAt *time.Time) bool {
	if strings.TrimSpace(comment.ID) == "" || strings.TrimSpace(comment.Message) == "" || !facebookCommentHasValidCreatedTime(comment) {
		return false
	}
	return boundAt == nil || !comment.CreatedTime.Before(boundAt.UTC())
}

func facebookCommentHasValidCreatedTime(comment facebookapi.LiveVideoComment) bool {
	return !comment.CreatedTime.IsZero() && strings.TrimSpace(comment.CreatedTimeRaw) != ""
}

func facebookCommentQuarantine(comment facebookapi.LiveVideoComment) domain.FacebookCommentQuarantine {
	reason := domain.FacebookCommentQuarantineInvalidCreatedTime
	if strings.TrimSpace(comment.CreatedTimeRaw) == "" {
		reason = domain.FacebookCommentQuarantineMissingCreatedTime
	}
	return domain.FacebookCommentQuarantine{
		SourceCommentID: strings.TrimSpace(comment.ID),
		AuthorID:        strings.TrimSpace(comment.AuthorID),
		AuthorName:      strings.TrimSpace(comment.AuthorName),
		Message:         strings.TrimSpace(comment.Message),
		CreatedTimeRaw:  comment.CreatedTimeRaw,
		Reason:          reason,
	}
}

// facebookNonRetryableIngestReason maps canonical-ingest errors that depend only
// on the comment itself to a quarantine reason. Other validation errors (for
// example binding mismatch) are not the comment's fault and stay retryable.
func facebookNonRetryableIngestReason(err error) string {
	if errors.Is(err, domain.ErrCommentIdempotencyConflict) {
		return domain.FacebookCommentQuarantineIdentityConflict
	}
	var validationErr *ValidationError
	if errors.As(err, &validationErr) && validationErr.Cause == nil && validationErr.Message == facebookOverLimitMessage {
		return domain.FacebookCommentQuarantineOverLimit
	}
	return ""
}

// facebookBoundedQuarantine keeps only a bounded message prefix: the full text
// of an over-limit comment is not needed as non-delivery evidence.
func facebookBoundedQuarantine(comment facebookapi.LiveVideoComment, reason string) domain.FacebookCommentQuarantine {
	q := facebookCommentQuarantine(comment)
	q.Reason = reason
	message := strings.ToValidUTF8(q.Message, "")
	if r := []rune(message); len(r) > domain.FacebookCommentQuarantineMessageMaxRunes {
		message = string(r[:domain.FacebookCommentQuarantineMessageMaxRunes])
	}
	q.Message = message
	return q
}

func facebookCommentFence(binding *domain.LiveCommentBinding, claimToken string) domain.FacebookCommentIntakeFence {
	return domain.FacebookCommentIntakeFence{
		BindingID:            binding.ID,
		ClaimToken:           claimToken,
		TenantID:             binding.TenantID,
		SessionID:            binding.SessionID,
		PlatformConnectionID: binding.PlatformConnectionID,
		ExternalAccountID:    binding.ExternalAccountID,
		ExternalLiveID:       binding.ExternalLiveID,
	}
}

const facebookHiddenAuthorPrefix = "facebook-hidden:"

// facebookHiddenAuthorID is a bounded, deterministic pseudonym for one comment (the Runtime
// limits viewer ids to 128 characters, and Graph comment ids can be long).
func facebookHiddenAuthorID(commentID string) string {
	sum := sha256.Sum256([]byte(commentID))
	return facebookHiddenAuthorPrefix + hex.EncodeToString(sum[:16])
}

func facebookChatRequest(binding *domain.LiveCommentBinding, comment facebookapi.LiveVideoComment) domain.ChatMessageRequest {
	userID := strings.TrimSpace(comment.AuthorID)
	metadata := map[string]any{
		"source":                 "facebook_graph_api",
		"facebook_live_video_id": binding.ExternalLiveID,
		"facebook_created_time":  comment.CreatedTimeRaw,
	}
	if comment.PermalinkURL != "" {
		// Consumed by ai-connector-service order tracking ("who closed"); it validates the host before storing.
		metadata["facebook_comment_permalink_url"] = comment.PermalinkURL
	}
	if comment.BroadcastOffsetSeconds != nil {
		// Consumed by ai-connector-service order tracking: the "0:24" Facebook shows on the replay.
		metadata["facebook_live_offset_seconds"] = *comment.BroadcastOffsetSeconds
	}
	if userID == "" {
		// Facebook hides `from` for commenters it does not disclose to this app. Downstream P0
		// provenance needs a non-empty viewer id, so the comment gets a per-comment pseudonymous
		// id (no identity is invented) and is flagged.
		userID = facebookHiddenAuthorID(comment.ID)
		metadata["facebook_author_hidden"] = true
	}
	return domain.ChatMessageRequest{
		EventID:              comment.ID,
		RequestID:            "facebook-" + comment.ID,
		CorrelationID:        binding.SessionID,
		IdempotencyKey:       "facebook:" + binding.ExternalLiveID + ":" + comment.ID,
		TenantID:             binding.TenantID,
		SessionID:            binding.SessionID,
		Platform:             domain.PlatformFacebook,
		PlatformConnectionID: binding.PlatformConnectionID,
		PlatformAccountID:    binding.ExternalAccountID,
		PlatformMessageID:    comment.ID,
		Message:              comment.Message,
		UserID:               userID,
		UserName:             comment.AuthorName,
		Timestamp:            comment.CreatedTime.Format(time.RFC3339Nano),
		Metadata:             metadata,
	}
}

func normalizeFacebookCollectorOptions(options FacebookCommentCollectorOptions) FacebookCommentCollectorOptions {
	if strings.TrimSpace(options.WorkerID) == "" {
		options.WorkerID = "facebook-comments-" + uuid.NewString()
	}
	if options.ScanInterval <= 0 {
		options.ScanInterval = 3 * time.Second
	}
	if options.LeaseDuration < time.Minute {
		options.LeaseDuration = 5 * time.Minute
	}
	if options.RefreshBefore <= 0 {
		options.RefreshBefore = 5 * time.Minute
	}
	if options.InitialHistoryGrace < 0 {
		options.InitialHistoryGrace = 0
	}
	if options.InitialHistoryGrace == 0 {
		options.InitialHistoryGrace = 10 * time.Second
	}
	if options.MinBackoff <= 0 {
		options.MinBackoff = 3 * time.Second
	}
	if options.MaxBackoff < options.MinBackoff {
		options.MaxBackoff = 5 * time.Minute
	}
	if options.BindingScanLimit < 1 {
		options.BindingScanLimit = 100
	}
	if options.BatchSize < 1 {
		options.BatchSize = 20
	}
	if options.BatchSize > 100 {
		options.BatchSize = 100
	}
	return options
}

func (c *FacebookCommentCollector) setRunning(value bool) {
	c.mu.Lock()
	c.running = value
	c.mu.Unlock()
}
