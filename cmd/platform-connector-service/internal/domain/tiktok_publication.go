package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrPublicationNotFound       = errors.New("TikTok publication not found")
	ErrPublicationConflict       = errors.New("publication request key reused with different content")
	ErrPublicationOutcomeUnknown = errors.New("publication outcome is not yet known")
)

type TikTokPublication struct {
	LastStatusCheckedAt   *time.Time `json:"last_status_checked_at,omitempty"`
	AutomaticCheckExpired bool       `json:"automatic_check_expired"`
	ID                    string     `json:"id"`
	RequestID             string     `json:"request_id"`
	TenantID              string     `json:"-"`
	ConnectionID          string     `json:"connection_id"`
	ExternalAccountID     string     `json:"-"`
	ActorID               string     `json:"-"`
	RequestHash           []byte     `json:"-"`
	Caption               string     `json:"caption"`
	PrivacyLevel          string     `json:"privacy_level"`
	Source                string     `json:"source"`
	Status                string     `json:"status"`
	PublishID             string     `json:"publish_id,omitempty"`
	FailReason            string     `json:"fail_reason,omitempty"`
	PostIDs               []string   `json:"publicaly_available_post_id"`
	UploadedBytes         int64      `json:"uploaded_bytes"`
	DownloadedBytes       int64      `json:"downloaded_bytes"`
	UploadURL             string     `json:"-"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
}

type TikTokPublicationPage struct {
	Items      []*TikTokPublication `json:"items"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

type TikTokPublicationWebhook struct {
	Event             string
	ExternalAccountID string
	PublishID         string
	PostID            string
	Reason            string
	CreatedAt         time.Time
}

type TikTokPublicationCheck struct {
	ID           string
	TenantID     string
	ConnectionID string
	PublishID    string
	Attempt      int
}

type TikTokPublicationReconciliationRepository interface {
	ClaimTikTokPublicationCheck(context.Context) (*TikTokPublicationCheck, error)
	FinishTikTokPublicationCheck(context.Context, TikTokPublicationCheck, time.Duration) error
	AcquireTikTokStatusRead(context.Context, string) (bool, error)
}

type TikTokPublicationRepository interface {
	TikTokPublicationReconciliationRepository
	GetTikTokPublicationByAccountPublishID(context.Context, string, string) (*TikTokPublication, error)
	ApplyTikTokPublicationWebhook(context.Context, TikTokPublicationWebhook) error
	GetTikTokPublicationRequest(context.Context, string, string, string) (*TikTokPublication, error)
	ReserveTikTokPublication(context.Context, *TikTokPublication) (bool, error)
	FinishTikTokPublication(context.Context, string, string, string, string, string, string) error
	GetTikTokPublicationByPublishID(context.Context, string, string, string) (*TikTokPublication, error)
	ListTikTokPublications(context.Context, string, string, string) (*TikTokPublicationPage, error)
	UpdateTikTokPublicationStatus(context.Context, string, string, string, TikTokPostStatusResponse, time.Time) error
}
