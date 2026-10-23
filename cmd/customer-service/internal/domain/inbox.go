package domain

import (
	"context"
	"encoding/base64"
	"github.com/google/uuid"
	"strings"
	"time"
)

type InboxAction struct {
	Kind       string  `json:"kind"`
	ResourceID *string `json:"resource_id"`
}
type InboxNotification struct {
	ID         string      `json:"id"`
	Kind       string      `json:"kind"`
	Outcome    string      `json:"outcome"`
	Title      string      `json:"title"`
	PlainText  string      `json:"plain_text"`
	Severity   string      `json:"severity"`
	CreatedAt  time.Time   `json:"created_at"`
	ReadAt     *time.Time  `json:"read_at"`
	ExpiresAt  time.Time   `json:"expires_at"`
	Action     InboxAction `json:"action"`
	DataOrigin string      `json:"data_origin"`
}
type InboxPage struct {
	Items       []InboxNotification `json:"items"`
	NextCursor  string              `json:"next_cursor"`
	UnreadCount int64               `json:"unread_count"`
}
type InboxReadResult struct {
	ID          string    `json:"id"`
	ReadAt      time.Time `json:"read_at"`
	UnreadCount int64     `json:"unread_count"`
}
type InboxCursor struct {
	CreatedAt time.Time
	ID        string
}

func (c InboxCursor) Encode() string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + c.ID))
}
func ParseInboxCursor(value string) (*InboxCursor, error) {
	if value == "" {
		return nil, nil
	}
	if len(value) > 256 {
		return nil, ErrInvalidInput
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return nil, ErrInvalidInput
	}
	parts := strings.Split(string(decoded), "|")
	if len(parts) != 2 {
		return nil, ErrInvalidInput
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return nil, ErrInvalidInput
	}
	id, err := uuid.Parse(parts[1])
	if err != nil || id.String() != parts[1] {
		return nil, ErrInvalidInput
	}
	return &InboxCursor{at, parts[1]}, nil
}

type InboxRepository interface {
	ListInbox(context.Context, string, string, int, *InboxCursor) (*InboxPage, error)
	ReadInbox(context.Context, string, string, string) (*InboxReadResult, error)
}
