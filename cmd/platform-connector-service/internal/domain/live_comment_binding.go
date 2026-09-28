package domain

import (
	"context"
	"errors"
	"time"
)

const (
	LiveCommentBindingDiscovering  = "discovering"
	LiveCommentBindingActive       = "active"
	LiveCommentBindingBackoff      = "backoff"
	LiveCommentBindingAuthRequired = "auth_required"
	LiveCommentBindingEnded        = "ended"
	LiveCommentBindingDisabled     = "disabled"
	LiveCommentBindingFailed       = "failed"
)

var (
	ErrLiveCommentBindingNotFound        = errors.New("live comment binding not found")
	ErrLiveCommentBindingClaimLost       = errors.New("live comment binding claim is no longer active")
	ErrProviderSubscriptionNotFound      = errors.New("provider subscription is not bound to a Livento session")
	ErrProviderSubscriptionMismatch      = errors.New("provider subscription does not match its Livento session binding")
	ErrProviderSubscriptionNotConfirmed  = errors.New("provider subscription callback has not been confirmed")
	ErrFacebookCommentQuarantineConflict = errors.New("facebook comment identity was reused with different non-deliverable evidence")
)

type LiveCommentBinding struct {
	ID                               string
	TenantID                         string
	SessionID                        string
	PlatformConnectionID             string
	Platform                         string
	ExternalAccountID                string
	ConnectionRevisionAt             time.Time
	SessionExternalLiveID            string
	ExternalLiveID                   string
	ExternalChatID                   string
	ProviderSubscriptionID           string
	ProviderSubscriptionType         string
	ProviderSubscriptionStatus       string
	ProviderSubscriptionRegisteredAt *time.Time
	ProviderSubscriptionVerifiedAt   *time.Time
	State                            string
	PageCursor                       string
	PollInterval                     time.Duration
	ConsecutiveFailures              int
	BoundAt                          *time.Time
}

type LiveCommentBindingRepository interface {
	EnsureEligibleYouTubeBindings(ctx context.Context, now time.Time, limit int) (int64, error)
	EnsureEligibleFacebookBindings(ctx context.Context, now, boundAt time.Time, limit int) (int64, error)
	EnsureEligibleTwitchBindings(ctx context.Context, now time.Time, limit int) (int64, error)
	ClaimDue(ctx context.Context, workerID string, now, leaseUntil time.Time) (*LiveCommentBinding, string, error)
	ClaimFacebookDue(ctx context.Context, workerID string, now, leaseUntil time.Time) (*LiveCommentBinding, string, error)
	ClaimTwitchRegistrationDue(ctx context.Context, workerID string, now, leaseUntil time.Time) (*LiveCommentBinding, string, error)
	BindDiscoveredChat(ctx context.Context, bindingID, claimToken, externalLiveID, externalChatID string, boundAt time.Time) error
	RegisterProviderSubscription(ctx context.Context, bindingID, claimToken, subscriptionID, subscriptionType, status string, registeredAt, nextCheckAt time.Time) error
	ConfirmProviderSubscription(ctx context.Context, platform, subscriptionID, subscriptionType, externalAccountID string, verifiedAt time.Time) (*LiveCommentBinding, error)
	ResolveProviderCommentBinding(ctx context.Context, platform, subscriptionID, subscriptionType, externalAccountID string, receivedAt time.Time) (*LiveCommentBinding, error)
	MarkProviderSubscriptionRevoked(ctx context.Context, platform, subscriptionID, subscriptionType, status string, revokedAt time.Time) error
	CompletePoll(ctx context.Context, bindingID, claimToken, pageCursor string, pollInterval time.Duration, completedAt time.Time) error
	CompleteFacebookPoll(ctx context.Context, bindingID, claimToken, pageCursor string, pollInterval time.Duration, completedAt time.Time) error
	MarkBackoff(ctx context.Context, bindingID, claimToken, errorCode string, nextPollAt time.Time) error
	MarkAuthRequired(ctx context.Context, bindingID, claimToken, errorCode string, at time.Time) error
	MarkEnded(ctx context.Context, bindingID, claimToken, reason string, endedAt time.Time) error
	// QuarantineFacebookComment durably records an invalid provider-time comment
	// only while the collector's live binding lease still authorizes this exact
	// tenant/session/Page/Live scope. It never creates canonical intake work.
	QuarantineFacebookComment(ctx context.Context, fence FacebookCommentIntakeFence, comment FacebookCommentQuarantine, observedAt time.Time) error
}
