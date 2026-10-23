package domain

import (
	"context"
	"errors"
	"time"
)

var ErrPhoneVerificationRequired = errors.New("phone verification unavailable")

type ContactInput struct {
	Phone        *string `json:"phone_e164"`
	EmailConsent string  `json:"survey_email_consent"`
	PhoneConsent string  `json:"survey_phone_consent"`
}
type ContactProfile struct {
	ContactInput
	UserID           string     `json:"user_id"`
	PhoneVerifiedAt  *time.Time `json:"phone_verified_at"`
	ConsentUpdatedAt time.Time  `json:"consent_updated_at"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}
type ContactRepository interface {
	ContactProfile(context.Context, string, *ContactInput) (*ContactProfile, error)
}
