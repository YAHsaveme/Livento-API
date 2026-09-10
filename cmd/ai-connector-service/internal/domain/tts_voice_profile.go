package domain

import (
	"context"
	"errors"
	"time"
)

const (
	TTSVoiceProviderAIRuntimeV1 = "ai-runtime-v1"

	TTSVoiceProfileKindPreset = "preset"
	TTSVoiceProfileKindCloned = "cloned"

	TTSVoiceProfileStatusProvisioning = "provisioning"
	TTSVoiceProfileStatusActive       = "active"
	TTSVoiceProfileStatusFailed       = "failed"
	TTSVoiceProfileStatusDeleted      = "deleted"

	TTSVoiceOperationStatePending        = "pending"
	TTSVoiceOperationStateLeased         = "leased"
	TTSVoiceOperationStateRetryWait      = "retry_wait"
	TTSVoiceOperationStateOperatorReview = "operator_review"
	TTSVoiceOperationStateCompleted      = "completed"
	TTSVoiceOperationStateFailed         = "failed"
)

var (
	ErrTTSVoiceProfileNotFound     = errors.New("TTS voice profile not found")
	ErrTTSVoiceProfileConflict     = errors.New("TTS voice profile idempotency conflict")
	ErrTTSVoiceProfilePending      = errors.New("TTS voice profile operation is pending")
	ErrTTSVoiceProfileQuota        = errors.New("custom voice slot quota exceeded")
	ErrTTSVoiceProviderUnavailable = errors.New("TTS voice profile provider is unavailable")
	ErrTTSVoiceReferenceTooLarge   = errors.New("reference WAV exceeds the configured byte limit")
	ErrTTSVoiceReferenceInvalid    = errors.New("reference audio must be a supported WAV up to 30 seconds")
	ErrTTSVoiceOperationLeaseLost  = errors.New("TTS voice profile operation lease was lost")
)

// TTSVoiceProfile is the provider-neutral, tenant-owned representation exposed
// to Livento clients. ProviderProfileID is backend-only by construction.
type TTSVoiceProfile struct {
	ID                string     `json:"id"`
	TenantID          string     `json:"-"`
	Provider          string     `json:"-"`
	ProviderProfileID string     `json:"-"`
	ProfileKind       string     `json:"profile_kind"`
	DisplayName       string     `json:"display_name"`
	Style             string     `json:"style"`
	Status            string     `json:"status"`
	IdempotencyKey    string     `json:"-"`
	RequestHash       string     `json:"-"`
	CreatedBy         string     `json:"-"`
	DeletedAt         *time.Time `json:"-"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

type TTSVoiceProfileClaim struct {
	Profile   *TTSVoiceProfile
	Operation *TTSVoiceProfileOperation
	Acquired  bool
	Duplicate bool
	Conflict  bool
	Pending   bool
}

// TTSVoiceProfileOperation is an internal saga record. ProviderProfileID and
// ProviderRequestKey must never be serialized into a customer-facing response.
// Reference audio is deliberately absent: cloned voice requests are never
// replayed after an ambiguous provider outcome.
type TTSVoiceProfileOperation struct {
	ID                 string     `json:"-"`
	TenantID           string     `json:"-"`
	ProfileID          string     `json:"-"`
	State              string     `json:"-"`
	ProviderRequestKey string     `json:"-"`
	ProviderProfileID  string     `json:"-"`
	ProfileKind        string     `json:"-"`
	DisplayName        string     `json:"-"`
	Style              string     `json:"-"`
	AttemptCount       int        `json:"-"`
	NextAttemptAt      *time.Time `json:"-"`
	LeaseOwner         string     `json:"-"`
	LeaseToken         string     `json:"-"`
	LeaseExpiresAt     *time.Time `json:"-"`
	LastErrorCode      string     `json:"-"`
	LastAttemptAt      *time.Time `json:"-"`
	CompletedAt        *time.Time `json:"-"`
	CreatedAt          time.Time  `json:"-"`
	UpdatedAt          time.Time  `json:"-"`
}

type TTSVoiceReconciliationCounts struct {
	Pending        int64 `json:"pending"`
	Leased         int64 `json:"leased"`
	RetryWait      int64 `json:"retry_wait"`
	OperatorReview int64 `json:"operator_review"`
	Completed      int64 `json:"completed"`
	Failed         int64 `json:"failed"`
}

type TTSVoiceProfileResolver interface {
	GetTTSVoiceProfile(ctx context.Context, tenantID, profileID string) (*TTSVoiceProfile, error)
}

type TTSVoiceProfileRepository interface {
	TTSVoiceProfileResolver
	ClaimTTSVoiceProfile(ctx context.Context, profile *TTSVoiceProfile) (*TTSVoiceProfileClaim, error)
	CompleteTTSVoiceProfile(ctx context.Context, tenantID, profileID, providerProfileID string) (*TTSVoiceProfile, error)
	FailTTSVoiceProfile(ctx context.Context, tenantID, profileID string) error
	ListTTSVoiceProfiles(ctx context.Context, tenantID string) ([]*TTSVoiceProfile, error)
	DeleteTTSVoiceProfile(ctx context.Context, tenantID, profileID string, deletedAt time.Time) error
	LeaseTTSVoiceProfileOperation(ctx context.Context, tenantID, profileID, workerID string, now, leaseUntil time.Time) (*TTSVoiceProfileOperation, error)
	LeaseDueTTSVoiceProfileOperations(ctx context.Context, workerID string, now, leaseUntil time.Time, limit int) ([]*TTSVoiceProfileOperation, error)
	RecoverExpiredTTSVoiceProfileOperations(ctx context.Context, now time.Time) (int64, error)
	CompleteTTSVoiceProfileOperation(ctx context.Context, operation *TTSVoiceProfileOperation, providerProfileID string, completedAt time.Time) (*TTSVoiceProfile, error)
	FailTTSVoiceProfileOperation(ctx context.Context, operation *TTSVoiceProfileOperation, errorCode string, failedAt time.Time) error
	RetryTTSVoiceProfileOperation(ctx context.Context, operation *TTSVoiceProfileOperation, providerProfileID, errorCode string, nextAttemptAt time.Time) error
	ReviewTTSVoiceProfileOperation(ctx context.Context, operation *TTSVoiceProfileOperation, providerProfileID, errorCode string, reviewedAt time.Time) error
	TTSVoiceProfileReconciliationCounts(ctx context.Context) (TTSVoiceReconciliationCounts, error)
}

type CreateTTSVoiceProfileRequest struct {
	DisplayName  string
	Style        string
	Preset       bool
	ReferenceWAV []byte
}

type TTSVoiceProfileUsecase interface {
	Create(ctx context.Context, tenantID, actorID, idempotencyKey string, req CreateTTSVoiceProfileRequest) (*TTSVoiceProfile, bool, error)
	List(ctx context.Context, tenantID string) ([]*TTSVoiceProfile, error)
	Delete(ctx context.Context, tenantID, profileID string) error
}
