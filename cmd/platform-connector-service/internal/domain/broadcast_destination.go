package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrBroadcastDestinationNotFound   = errors.New("broadcast destination not found")
	ErrBroadcastDestinationDisabled   = errors.New("broadcast destination is disabled")
	ErrBroadcastDestinationHostDenied = errors.New("broadcast destination host is not allowed")
)

type BroadcastDestination struct {
	ID          string     `json:"id"`
	TenantID    string     `json:"tenant_id"`
	Platform    string     `json:"platform"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	RedactedURL string     `json:"redacted_url"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	DeletedAt   *time.Time `json:"-"`
}

type CreateBroadcastDestinationRequest struct {
	Platform  string `json:"platform"`
	Name      string `json:"name"`
	RTMPURL   string `json:"rtmp_url,omitempty"`
	StreamURL string `json:"stream_url,omitempty"`
	StreamKey string `json:"stream_key,omitempty"`
}

type ResolveBroadcastDestinationsRequest struct {
	TenantID       string   `json:"tenant_id"`
	DestinationIDs []string `json:"destination_ids"`
}

type ResolvedBroadcastDestination struct {
	ID       string `json:"id"`
	Platform string `json:"platform"`
	URL      string `json:"url"`
}

type BroadcastDestinationRepository interface {
	CreateBroadcastDestination(ctx context.Context, destination BroadcastDestination, plaintextURL string) (*BroadcastDestination, error)
	ListBroadcastDestinations(ctx context.Context, tenantID, platform string) ([]BroadcastDestination, error)
	DisableBroadcastDestination(ctx context.Context, tenantID, destinationID string) error
	ResolveBroadcastDestinations(ctx context.Context, tenantID string, destinationIDs []string) ([]ResolvedBroadcastDestination, error)
}
