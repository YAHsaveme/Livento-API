package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/twitchapi"
)

const twitchChatMessageSubscriptionType = "channel.chat.message"

type TwitchEventSubClient interface {
	CreateChatSubscription(ctx context.Context, broadcasterUserID string) (*twitchapi.Subscription, error)
	GetSubscription(ctx context.Context, subscriptionID string) (*twitchapi.Subscription, error)
}

type TwitchEventSubManagerOptions struct {
	Enabled          bool
	WorkerID         string
	ScanInterval     time.Duration
	LeaseDuration    time.Duration
	PendingCheck     time.Duration
	MinBackoff       time.Duration
	MaxBackoff       time.Duration
	BindingScanLimit int
	BatchSize        int
}

func DefaultTwitchEventSubManagerOptions() TwitchEventSubManagerOptions {
	return TwitchEventSubManagerOptions{
		ScanInterval:     2 * time.Second,
		LeaseDuration:    30 * time.Second,
		PendingCheck:     30 * time.Second,
		MinBackoff:       2 * time.Second,
		MaxBackoff:       5 * time.Minute,
		BindingScanLimit: 100,
		BatchSize:        10,
	}
}

type TwitchEventSubManager struct {
	repository domain.LiveCommentBindingRepository
	client     TwitchEventSubClient
	logger     *slog.Logger
	clock      Clock
	options    TwitchEventSubManagerOptions

	mu               sync.RWMutex
	running          bool
	lastCycleAt      time.Time
	lastCycleSuccess time.Time
	lastCycleError   error
}

func NewTwitchEventSubManager(
	repository domain.LiveCommentBindingRepository,
	client TwitchEventSubClient,
	logger *slog.Logger,
	options TwitchEventSubManagerOptions,
	clock Clock,
) (*TwitchEventSubManager, error) {
	if repository == nil || client == nil {
		return nil, errors.New("Twitch EventSub manager requires repository and client")
	}
	defaults := DefaultTwitchEventSubManagerOptions()
	if options.WorkerID = strings.TrimSpace(options.WorkerID); options.WorkerID == "" {
		options.WorkerID = "twitch-eventsub-" + uuid.NewString()
	}
	if options.ScanInterval <= 0 {
		options.ScanInterval = defaults.ScanInterval
	}
	if options.LeaseDuration <= 0 {
		options.LeaseDuration = defaults.LeaseDuration
	}
	if options.PendingCheck <= 0 {
		options.PendingCheck = defaults.PendingCheck
	}
	if options.MinBackoff <= 0 {
		options.MinBackoff = defaults.MinBackoff
	}
	if options.MaxBackoff <= 0 {
		options.MaxBackoff = defaults.MaxBackoff
	}
	if options.MaxBackoff < options.MinBackoff {
		options.MaxBackoff = options.MinBackoff
	}
	if options.BindingScanLimit <= 0 {
		options.BindingScanLimit = defaults.BindingScanLimit
	}
	if options.BatchSize <= 0 {
		options.BatchSize = defaults.BatchSize
	}
	if options.BatchSize > 100 {
		options.BatchSize = 100
	}
	if logger == nil {
		logger = slog.Default()
	}
	if clock == nil {
		clock = realClock{}
	}
	return &TwitchEventSubManager{repository: repository, client: client, logger: logger, clock: clock, options: options}, nil
}

func (m *TwitchEventSubManager) Run(ctx context.Context) error {
	if !m.options.Enabled {
		return nil
	}
	m.setRunning(true)
	defer m.setRunning(false)
	m.runAndRecordCycle(ctx)
	ticker := time.NewTicker(m.options.ScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			m.runAndRecordCycle(ctx)
		}
	}
}

func (m *TwitchEventSubManager) Ready() error {
	if !m.options.Enabled {
		return nil
	}
	m.mu.RLock()
	running := m.running
	lastCycle := m.lastCycleAt
	lastSuccess := m.lastCycleSuccess
	lastErr := m.lastCycleError
	m.mu.RUnlock()
	if !running {
		return errors.New("Twitch EventSub manager is not running")
	}
	if lastCycle.IsZero() {
		return errors.New("Twitch EventSub manager is initializing")
	}
	if lastErr == nil && !lastSuccess.IsZero() {
		return nil
	}
	staleAfter := maxDuration(3*m.options.ScanInterval, time.Minute)
	if lastSuccess.IsZero() || m.clock.Now().UTC().Sub(lastSuccess) > staleAfter {
		return fmt.Errorf("Twitch EventSub database sweep is unhealthy: %w", lastErr)
	}
	return nil
}

func (m *TwitchEventSubManager) runAndRecordCycle(ctx context.Context) {
	err := m.reconcile(ctx)
	now := m.clock.Now().UTC()
	m.mu.Lock()
	m.lastCycleAt = now
	m.lastCycleError = err
	if err == nil {
		m.lastCycleSuccess = now
	}
	m.mu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) {
		m.logger.Error("Twitch EventSub reconciliation failed", "error_kind", "twitch_eventsub_reconcile")
	}
}

func (m *TwitchEventSubManager) setRunning(value bool) {
	m.mu.Lock()
	m.running = value
	m.mu.Unlock()
}

func (m *TwitchEventSubManager) reconcile(ctx context.Context) error {
	now := m.clock.Now().UTC()
	if _, err := m.repository.EnsureEligibleTwitchBindings(ctx, now, m.options.BindingScanLimit); err != nil {
		return fmt.Errorf("ensure Twitch live comment bindings: %w", err)
	}
	for range m.options.BatchSize {
		binding, claimToken, err := m.repository.ClaimTwitchRegistrationDue(ctx, m.options.WorkerID, now, now.Add(m.options.LeaseDuration))
		if err != nil {
			return fmt.Errorf("claim Twitch live comment binding: %w", err)
		}
		if binding == nil {
			return nil
		}
		m.processClaim(ctx, binding, claimToken)
	}
	return nil
}

func (m *TwitchEventSubManager) processClaim(ctx context.Context, binding *domain.LiveCommentBinding, claimToken string) {
	now := m.clock.Now().UTC()
	var subscription *twitchapi.Subscription
	var err error
	if strings.TrimSpace(binding.ProviderSubscriptionID) == "" {
		subscription, err = m.client.CreateChatSubscription(ctx, binding.ExternalAccountID)
	} else {
		subscription, err = m.client.GetSubscription(ctx, binding.ProviderSubscriptionID)
		if errors.Is(err, twitchapi.ErrNotFound) {
			subscription, err = m.client.CreateChatSubscription(ctx, binding.ExternalAccountID)
		}
	}
	if err != nil {
		m.backoff(ctx, binding, claimToken, "twitch_eventsub_provider_error")
		return
	}
	if subscription == nil || strings.TrimSpace(subscription.ID) == "" || subscription.Type != twitchChatMessageSubscriptionType {
		m.backoff(ctx, binding, claimToken, "twitch_eventsub_invalid_response")
		return
	}
	if broadcaster := strings.TrimSpace(subscription.Condition["broadcaster_user_id"]); broadcaster != "" && broadcaster != binding.ExternalAccountID {
		m.backoff(ctx, binding, claimToken, "twitch_eventsub_condition_mismatch")
		return
	}
	if err := m.repository.RegisterProviderSubscription(
		ctx,
		binding.ID,
		claimToken,
		subscription.ID,
		subscription.Type,
		subscription.Status,
		now,
		now.Add(m.options.PendingCheck),
	); err != nil {
		m.logger.Error("failed to persist Twitch EventSub subscription", "error_kind", "twitch_eventsub_persist")
		return
	}
	m.logger.Info("Twitch EventSub subscription registered",
		"binding_id", binding.ID,
		"tenant_id", binding.TenantID,
		"session_id", binding.SessionID,
		"status", subscription.Status,
	)
}

func (m *TwitchEventSubManager) backoff(ctx context.Context, binding *domain.LiveCommentBinding, claimToken, code string) {
	delay := exponentialCollectorBackoff(binding.ConsecutiveFailures, m.options.MinBackoff, m.options.MaxBackoff)
	if err := m.repository.MarkBackoff(ctx, binding.ID, claimToken, code, m.clock.Now().UTC().Add(delay)); err != nil {
		m.logger.Error("failed to back off Twitch EventSub binding", "error_kind", "twitch_eventsub_backoff")
	}
}
