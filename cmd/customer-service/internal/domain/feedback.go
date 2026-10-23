package domain

import (
	"context"
	"errors"
	"time"
)

var ErrFeedbackConflict = errors.New("feedback idempotency key reused")
var ErrFeedbackRate = errors.New("feedback rate exceeded")

type FeedbackInput struct {
	Category      string `json:"category"`
	Rating        *int   `json:"rating,omitempty"`
	Message       string `json:"message"`
	AllowFollowUp bool   `json:"allow_follow_up"`
}
type Feedback struct {
	FeedbackInput
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	CreatedAt time.Time `json:"created_at"`
}
type FeedbackRepository interface {
	SubmitFeedback(context.Context, string, string, string, FeedbackInput) (*Feedback, bool, error)
}
