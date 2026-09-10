package usecase

import (
	"context"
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
	"github.com/livento/livento/cmd/platform-connector-service/internal/youtubeapi"
)

type YouTubeLiveAPI interface {
	ListActiveBroadcasts(ctx context.Context, accessToken string) ([]youtubeapi.LiveBroadcast, error)
	ListLiveChatMessages(ctx context.Context, accessToken, liveChatID, pageToken string) (*youtubeapi.LiveChatPage, error)
}

type PlatformAccessTokenProvider interface {
	EnsureAccessToken(ctx context.Context, tenantID, platform, connectionID string, refreshBefore time.Duration) (string, error)
}

type CanonicalChatIngestor interface {
	IngestChatMessage(ctx context.Context, req domain.ChatMessageRequest) (*domain.IngestionResult, error)
}

type YouTubeCommentCollectorOptions struct {
	Enabled             bool
	WorkerID            string
	ScanInterval        time.Duration
	LeaseDuration       time.Duration
	RefreshBefore       time.Duration
	InitialHistoryGrace time.Duration
	DiscoveryRetry      time.Duration
	MinBackoff          time.Duration
	MaxBackoff          time.Duration
	BindingScanLimit    int
	BatchSize           int
}

type YouTubeCommentCollector struct {
	repository    domain.LiveCommentBindingRepository
	tokenProvider PlatformAccessTokenProvider
	api           YouTubeLiveAPI
	ingestor      CanonicalChatIngestor
	logger        *slog.Logger
	options       YouTubeCommentCollectorOptions
	clock         Clock

	mu               sync.RWMutex
	running          bool
	lastCycleAt      time.Time
	lastCycleSuccess time.Time
	lastCycleError   error
}

func NewYouTubeCommentCollector(
	repository domain.LiveCommentBindingRepository,
	tokenProvider PlatformAccessTokenProvider,
	api YouTubeLiveAPI,
	ingestor CanonicalChatIngestor,
	logger *slog.Logger,
	options YouTubeCommentCollectorOptions,
	clock Clock,
) *YouTubeCommentCollector {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if clock == nil {
		clock = realClock{}
	}
	options = normalizeYouTubeCollectorOptions(options)
	return &YouTubeCommentCollector{
		repository: repository, tokenProvider: tokenProvider, api: api,
		ingestor: ingestor, logger: logger, options: options, clock: clock,
	}
}

func (c *YouTubeCommentCollector) Run(ctx context.Context) error {
	if !c.options.Enabled {
		return nil
	}
	if c.repository == nil || c.tokenProvider == nil || c.api == nil || c.ingestor == nil {
		return errors.New("YouTube comment collector dependencies are incomplete")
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

func (c *YouTubeCommentCollector) Ready() error {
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
		return errors.New("YouTube comment collector is not running")
	}
	if lastCycle.IsZero() {
		return errors.New("YouTube comment collector is initializing")
	}
	if lastErr == nil && !lastSuccess.IsZero() {
		return nil
	}
	staleAfter := maxDuration(3*c.options.ScanInterval, time.Minute)
	if lastSuccess.IsZero() || c.clock.Now().UTC().Sub(lastSuccess) > staleAfter {
		return fmt.Errorf("YouTube comment collector database sweep is unhealthy: %w", lastErr)
	}
	return nil
}

func (c *YouTubeCommentCollector) runAndRecordCycle(ctx context.Context) {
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
		c.logger.Error("YouTube comment collector sweep failed", "error_type", collectorErrorCode(err))
	}
}

func (c *YouTubeCommentCollector) runCycle(ctx context.Context) error {
	now := c.clock.Now().UTC()
	if _, err := c.repository.EnsureEligibleYouTubeBindings(ctx, now, c.options.BindingScanLimit); err != nil {
		return fmt.Errorf("ensure YouTube comment bindings: %w", err)
	}
	for processed := 0; processed < c.options.BatchSize; processed++ {
		binding, claimToken, err := c.repository.ClaimDue(ctx, c.options.WorkerID, c.clock.Now().UTC(), c.clock.Now().UTC().Add(c.options.LeaseDuration))
		if err != nil {
			return fmt.Errorf("claim YouTube comment binding: %w", err)
		}
		if binding == nil {
			return nil
		}
		c.processClaim(ctx, binding, claimToken)
	}
	return nil
}

func (c *YouTubeCommentCollector) processClaim(ctx context.Context, binding *domain.LiveCommentBinding, claimToken string) {
	accessToken, err := c.tokenProvider.EnsureAccessToken(
		ctx,
		binding.TenantID,
		domain.PlatformYouTube,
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

	if strings.TrimSpace(binding.ExternalChatID) == "" {
		broadcast, discoveryErr := c.discoverBroadcast(ctx, accessToken, binding)
		if discoveryErr != nil {
			c.handleProviderFailure(ctx, binding, claimToken, discoveryErr, true)
			return
		}
		boundAt := c.clock.Now().UTC().Add(-c.options.InitialHistoryGrace)
		if err := c.repository.BindDiscoveredChat(ctx, binding.ID, claimToken, broadcast.ID, broadcast.LiveChatID, boundAt); err != nil {
			c.logger.Warn("YouTube binding discovery claim was lost", "tenant_id", binding.TenantID, "session_id", binding.SessionID)
			return
		}
		binding.ExternalLiveID = broadcast.ID
		binding.ExternalChatID = broadcast.LiveChatID
		binding.BoundAt = &boundAt
		binding.PageCursor = ""
	}

	page, err := c.api.ListLiveChatMessages(ctx, accessToken, binding.ExternalChatID, binding.PageCursor)
	if err != nil {
		c.handleProviderFailure(ctx, binding, claimToken, err, false)
		return
	}
	if page == nil {
		c.backoffClaim(ctx, binding, claimToken, "youtube_chat_empty_response", 0)
		return
	}
	for _, message := range page.Messages {
		if !collectorMessageEligible(message, binding.BoundAt) {
			continue
		}
		if _, err := c.ingestor.IngestChatMessage(ctx, youtubeChatRequest(binding, message, c.clock.Now().UTC())); err != nil {
			if errors.Is(err, domain.ErrCommentSessionNotFound) {
				_ = c.repository.MarkEnded(ctx, binding.ID, claimToken, "session_not_found", c.clock.Now().UTC())
				return
			}
			c.backoffClaim(ctx, binding, claimToken, "canonical_ingestion_failed", 0)
			return
		}
	}
	if page.OfflineAt != nil {
		_ = c.repository.MarkEnded(ctx, binding.ID, claimToken, "live_chat_offline", page.OfflineAt.UTC())
		return
	}
	if err := c.repository.CompletePoll(ctx, binding.ID, claimToken, page.NextPageToken, page.PollingInterval, c.clock.Now().UTC()); err != nil {
		c.logger.Warn("YouTube comment cursor claim was lost", "tenant_id", binding.TenantID, "session_id", binding.SessionID)
	}
}

func (c *YouTubeCommentCollector) discoverBroadcast(
	ctx context.Context,
	accessToken string,
	binding *domain.LiveCommentBinding,
) (*youtubeapi.LiveBroadcast, error) {
	broadcasts, err := c.api.ListActiveBroadcasts(ctx, accessToken)
	if err != nil {
		return nil, err
	}
	expectedID := strings.TrimSpace(binding.SessionExternalLiveID)
	if expectedID != "" {
		for index := range broadcasts {
			if broadcasts[index].ID == expectedID {
				return &broadcasts[index], nil
			}
		}
		return nil, &collectorProviderError{code: "configured_broadcast_not_active", retryAfter: c.options.DiscoveryRetry}
	}
	if len(broadcasts) == 0 {
		return nil, &collectorProviderError{code: "no_active_broadcast", retryAfter: c.options.DiscoveryRetry}
	}
	if len(broadcasts) > 1 {
		return nil, &collectorProviderError{code: "ambiguous_active_broadcast", retryAfter: c.options.DiscoveryRetry}
	}
	return &broadcasts[0], nil
}

func (c *YouTubeCommentCollector) handleProviderFailure(
	ctx context.Context,
	binding *domain.LiveCommentBinding,
	claimToken string,
	err error,
	discovery bool,
) {
	var apiErr *youtubeapi.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Reason {
		case "liveChatEnded", "liveChatDisabled":
			_ = c.repository.MarkEnded(ctx, binding.ID, claimToken, apiErr.Reason, c.clock.Now().UTC())
			return
		}
		if apiErr.StatusCode == http.StatusUnauthorized || apiErr.Reason == "authError" || apiErr.Reason == "insufficientPermissions" {
			_ = c.repository.MarkAuthRequired(ctx, binding.ID, claimToken, "authorization_required", c.clock.Now().UTC())
			return
		}
		c.backoffClaim(ctx, binding, claimToken, apiErr.Reason, apiErr.RetryAfter)
		return
	}
	var providerErr *collectorProviderError
	if errors.As(err, &providerErr) {
		c.backoffClaim(ctx, binding, claimToken, providerErr.code, providerErr.retryAfter)
		return
	}
	code := "youtube_discovery_failed"
	if !discovery {
		code = "youtube_chat_poll_failed"
	}
	c.backoffClaim(ctx, binding, claimToken, code, 0)
}

func (c *YouTubeCommentCollector) backoffClaim(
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

func youtubeChatRequest(binding *domain.LiveCommentBinding, message youtubeapi.LiveChatMessage, fallbackPublishedAt time.Time) domain.ChatMessageRequest {
	metadata := map[string]any{
		"source":               "youtube_api",
		"youtube_live_id":      binding.ExternalLiveID,
		"youtube_live_chat_id": binding.ExternalChatID,
		"message_type":         message.Type,
		"author_avatar_url":    message.AuthorAvatarURL,
		"is_chat_owner":        message.IsChatOwner,
		"is_chat_moderator":    message.IsChatModerator,
		"is_chat_sponsor":      message.IsChatSponsor,
	}
	if message.SuperChatAmount != "" {
		metadata["super_chat_amount_display"] = message.SuperChatAmount
	}
	if message.SuperChatCurrency != "" {
		metadata["super_chat_currency"] = message.SuperChatCurrency
	}
	publishedAt := message.PublishedAt
	if publishedAt.IsZero() {
		publishedAt = fallbackPublishedAt.UTC()
	}
	return domain.ChatMessageRequest{
		EventID:              message.ID,
		RequestID:            "youtube-" + message.ID,
		CorrelationID:        binding.SessionID,
		IdempotencyKey:       "youtube:" + binding.ExternalChatID + ":" + message.ID,
		TenantID:             binding.TenantID,
		SessionID:            binding.SessionID,
		Platform:             domain.PlatformYouTube,
		PlatformConnectionID: binding.PlatformConnectionID,
		PlatformAccountID:    binding.ExternalAccountID,
		PlatformMessageID:    message.ID,
		Message:              message.Text(),
		UserID:               message.AuthorChannelID,
		UserName:             message.AuthorDisplayName,
		Timestamp:            publishedAt.Format(time.RFC3339Nano),
		Metadata:             metadata,
	}
}

func collectorMessageEligible(message youtubeapi.LiveChatMessage, boundAt *time.Time) bool {
	if strings.TrimSpace(message.ID) == "" || strings.TrimSpace(message.Text()) == "" || !message.HasDisplayContent {
		return false
	}
	return boundAt == nil || message.PublishedAt.IsZero() || !message.PublishedAt.Before(boundAt.UTC())
}

type collectorProviderError struct {
	code       string
	retryAfter time.Duration
}

func (e *collectorProviderError) Error() string { return e.code }

func exponentialCollectorBackoff(failures int, minimum, maximum time.Duration) time.Duration {
	if failures < 0 {
		failures = 0
	}
	if failures > 8 {
		failures = 8
	}
	delay := minimum * time.Duration(1<<failures)
	if delay > maximum {
		return maximum
	}
	return delay
}

func normalizeYouTubeCollectorOptions(options YouTubeCommentCollectorOptions) YouTubeCommentCollectorOptions {
	if strings.TrimSpace(options.WorkerID) == "" {
		options.WorkerID = "youtube-comments-" + uuid.NewString()
	}
	if options.ScanInterval <= 0 {
		options.ScanInterval = 2 * time.Second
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
	if options.DiscoveryRetry <= 0 {
		options.DiscoveryRetry = 15 * time.Second
	}
	if options.MinBackoff <= 0 {
		options.MinBackoff = 2 * time.Second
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
	if options.BatchSize > 200 {
		options.BatchSize = 200
	}
	return options
}

func collectorErrorCode(err error) string {
	if err == nil {
		return ""
	}
	return collectorErrorCodeValue(fmt.Sprintf("%T", err))
}

func collectorErrorCodeValue(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "collector_error"
	}
	if len(value) > 128 {
		return value[:128]
	}
	return value
}

func (c *YouTubeCommentCollector) setRunning(value bool) {
	c.mu.Lock()
	c.running = value
	c.mu.Unlock()
}

func maxDuration(left, right time.Duration) time.Duration {
	if left > right {
		return left
	}
	return right
}
