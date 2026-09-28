package domain

import (
	"context"
	"errors"
	"time"
)

const (
	FacebookLiveBindingStateCreating               = "creating"
	FacebookLiveBindingStateBound                  = "bound"
	FacebookLiveBindingStatePublished              = "published"
	FacebookLiveBindingStateEnded                  = "ended"
	FacebookLiveBindingStateFailed                 = "failed"
	FacebookLiveBindingStateReconciliationRequired = "reconciliation_required"
)

var (
	ErrFacebookLiveBindingNotFound           = errors.New("facebook live binding not found")
	ErrFacebookLiveBindingOwnership          = errors.New("facebook live binding ownership mismatch")
	ErrFacebookLiveBindingInProgress         = errors.New("facebook live binding is already being created")
	ErrFacebookLiveReconciliationRequired    = errors.New("facebook live creation outcome requires reconciliation")
	ErrFacebookLiveDestinationMissing        = errors.New("facebook live destination is missing")
	ErrFacebookLiveProviderStateIncompatible = errors.New("facebook live provider state is incompatible")
	ErrFacebookLiveAccessDenied              = errors.New("facebook live access is not permitted")
)

// FacebookLiveBinding is server-owned. DestinationID identifies an encrypted
// destination-vault record; credentials never appear in this model.
type FacebookLiveBinding struct {
	ID                   string    `json:"id"`
	TenantID             string    `json:"tenant_id"`
	SessionID            string    `json:"session_id"`
	PlatformConnectionID string    `json:"platform_connection_id"`
	PageID               string    `json:"page_id"`
	ExternalSessionID    string    `json:"external_session_id"`
	DestinationID        string    `json:"destination_id"`
	ProviderStatus       string    `json:"provider_status"`
	State                string    `json:"state"`
	CorrelationID        string    `json:"correlation_id"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

type FacebookLiveBindingRequest struct {
	TenantID             string
	SessionID            string
	PlatformConnectionID string
	PageID               string
	ExistingLiveID       string
	ActorID              string
}

// FacebookLiveBindingRepository is the canonical persistence boundary shared
// by Live lifecycle, comment collection, and later media egress. Reserve must
// be atomic on tenant/session and never return a second acquired record.
type FacebookLiveBindingRepository interface {
	ReserveFacebookLiveBinding(ctx context.Context, request FacebookLiveBindingRequest) (*FacebookLiveBinding, bool, error)
	GetFacebookLiveBinding(ctx context.Context, tenantID, sessionID string) (*FacebookLiveBinding, error)
	CompleteFacebookLiveBinding(ctx context.Context, bindingID, externalSessionID, destinationURL, providerStatus, state, actorID string) (*FacebookLiveBinding, error)
	MarkFacebookLiveBinding(ctx context.Context, bindingID, state, providerStatus string) (*FacebookLiveBinding, error)
}
