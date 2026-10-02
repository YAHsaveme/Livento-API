package usecase

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/twitchapi"
)

func TestTwitchEventSubManagerCreatesAndPersistsServerOwnedSubscription(t *testing.T) {
	repository := &fakeTwitchEventSubRepository{binding: &domain.LiveCommentBinding{
		ID: "binding-1", TenantID: "tenant-1", SessionID: "session-1",
		Platform: domain.PlatformTwitch, ExternalAccountID: "broadcaster-1",
	}}
	client := &fakeTwitchEventSubClient{subscription: &twitchapi.Subscription{
		ID: "provider-sub-1", Type: twitchChatMessageSubscriptionType,
		Status:    "webhook_callback_verification_pending",
		Condition: map[string]string{"broadcaster_user_id": "broadcaster-1"},
	}}
	manager, err := NewTwitchEventSubManager(repository, client, slog.New(slog.NewTextHandler(io.Discard, nil)), TwitchEventSubManagerOptions{
		Enabled: true, WorkerID: "worker-1", BatchSize: 1,
	}, fixedClock{})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if repository.registeredID != "provider-sub-1" || repository.registeredType != twitchChatMessageSubscriptionType {
		t.Fatalf("subscription was not persisted: id=%q type=%q", repository.registeredID, repository.registeredType)
	}
	if client.createdFor != "broadcaster-1" {
		t.Fatalf("created for %q", client.createdFor)
	}
}

type fakeTwitchEventSubClient struct {
	subscription *twitchapi.Subscription
	createdFor   string
}

func (c *fakeTwitchEventSubClient) CreateChatSubscription(_ context.Context, broadcasterUserID string) (*twitchapi.Subscription, error) {
	c.createdFor = broadcasterUserID
	return c.subscription, nil
}

func (c *fakeTwitchEventSubClient) GetSubscription(context.Context, string) (*twitchapi.Subscription, error) {
	return nil, twitchapi.ErrNotFound
}

type fakeTwitchEventSubRepository struct {
	binding        *domain.LiveCommentBinding
	claimed        bool
	registeredID   string
	registeredType string
	confirmedID    string
	resolvedID     string
	revokedID      string
}

func (r *fakeTwitchEventSubRepository) EnsureEligibleYouTubeBindings(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

func (r *fakeTwitchEventSubRepository) EnsureEligibleFacebookBindings(context.Context, time.Time, time.Time, int) (int64, error) {
	return 0, nil
}
func (r *fakeTwitchEventSubRepository) EnsureEligibleTwitchBindings(context.Context, time.Time, int) (int64, error) {
	return 1, nil
}
func (r *fakeTwitchEventSubRepository) ClaimDue(context.Context, string, time.Time, time.Time) (*domain.LiveCommentBinding, string, error) {
	return nil, "", nil
}

func (r *fakeTwitchEventSubRepository) ClaimFacebookDue(context.Context, string, time.Time, time.Time) (*domain.LiveCommentBinding, string, error) {
	return nil, "", nil
}
func (r *fakeTwitchEventSubRepository) ClaimTwitchRegistrationDue(context.Context, string, time.Time, time.Time) (*domain.LiveCommentBinding, string, error) {
	if r.claimed {
		return nil, "", nil
	}
	r.claimed = true
	return r.binding, "claim-1", nil
}
func (r *fakeTwitchEventSubRepository) BindDiscoveredChat(context.Context, string, string, string, string, time.Time) error {
	return nil
}
func (r *fakeTwitchEventSubRepository) RegisterProviderSubscription(_ context.Context, _, _, subscriptionID, subscriptionType, _ string, _, _ time.Time) error {
	r.registeredID, r.registeredType = subscriptionID, subscriptionType
	return nil
}
func (r *fakeTwitchEventSubRepository) ConfirmProviderSubscription(_ context.Context, platform, subscriptionID, subscriptionType, externalAccountID string, _ time.Time) (*domain.LiveCommentBinding, error) {
	if r.binding == nil || platform != domain.PlatformTwitch || subscriptionID != "provider-sub-1" || subscriptionType != twitchChatMessageSubscriptionType || externalAccountID != r.binding.ExternalAccountID {
		return nil, domain.ErrProviderSubscriptionNotFound
	}
	r.confirmedID = subscriptionID
	return r.binding, nil
}
func (r *fakeTwitchEventSubRepository) ResolveProviderCommentBinding(_ context.Context, platform, subscriptionID, subscriptionType, externalAccountID string, _ time.Time) (*domain.LiveCommentBinding, error) {
	if r.binding == nil || platform != domain.PlatformTwitch || subscriptionID != "provider-sub-1" || subscriptionType != twitchChatMessageSubscriptionType || externalAccountID != r.binding.ExternalAccountID {
		return nil, domain.ErrProviderSubscriptionNotFound
	}
	r.resolvedID = subscriptionID
	return r.binding, nil
}
func (r *fakeTwitchEventSubRepository) MarkProviderSubscriptionRevoked(_ context.Context, platform, subscriptionID, subscriptionType, _ string, _ time.Time) error {
	if platform != domain.PlatformTwitch || subscriptionType != twitchChatMessageSubscriptionType {
		return errors.New("unexpected subscription")
	}
	r.revokedID = subscriptionID
	return nil
}
func (r *fakeTwitchEventSubRepository) CompletePoll(context.Context, string, string, string, time.Duration, time.Time) error {
	return nil
}

func (r *fakeTwitchEventSubRepository) CompleteFacebookPoll(context.Context, string, string, string, time.Duration, time.Time) error {
	return nil
}
func (r *fakeTwitchEventSubRepository) MarkBackoff(context.Context, string, string, string, time.Time) error {
	return nil
}
func (r *fakeTwitchEventSubRepository) MarkAuthRequired(context.Context, string, string, string, time.Time) error {
	return nil
}
func (r *fakeTwitchEventSubRepository) MarkEnded(context.Context, string, string, string, time.Time) error {
	return nil
}

func (r *fakeTwitchEventSubRepository) QuarantineFacebookComment(context.Context, domain.FacebookCommentIntakeFence, domain.FacebookCommentQuarantine, time.Time) error {
	return nil
}
