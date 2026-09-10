package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	defaultTTSVoiceMaxReferenceWAVBytes = 1 << 20
	maxTTSVoiceReferenceSeconds         = 30
	maxTTSVoiceDisplayNameRunes         = 128
	maxTTSVoiceStyleRunes               = 64
	defaultTTSVoiceOperationLease       = 90 * time.Second
)

var allowedTTSVoiceSampleRates = map[uint32]struct{}{
	8000: {}, 16000: {}, 22050: {}, 24000: {}, 44100: {}, 48000: {},
}

var allowedTTSVoiceBitsPerSample = map[uint16]struct{}{
	8: {}, 16: {}, 24: {}, 32: {},
}

type TTSVoiceProfileOptions struct {
	MaxReferenceWAVBytes int64
	Clock                func() time.Time
	OperationLease       time.Duration
	WorkerID             string
}

type ttsVoiceProfileUsecase struct {
	repo                 domain.TTSVoiceProfileRepository
	provider             TTSVoiceProviderClient
	maxReferenceWAVBytes int64
	clock                func() time.Time
	operationLease       time.Duration
	workerID             string
}

func NewTTSVoiceProfileUsecase(
	repo domain.TTSVoiceProfileRepository,
	provider TTSVoiceProviderClient,
	opts TTSVoiceProfileOptions,
) domain.TTSVoiceProfileUsecase {
	if opts.MaxReferenceWAVBytes <= 0 || opts.MaxReferenceWAVBytes > defaultTTSVoiceMaxReferenceWAVBytes {
		opts.MaxReferenceWAVBytes = defaultTTSVoiceMaxReferenceWAVBytes
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	if opts.OperationLease < 5*time.Second || opts.OperationLease > 30*time.Minute {
		opts.OperationLease = defaultTTSVoiceOperationLease
	}
	opts.WorkerID = strings.TrimSpace(opts.WorkerID)
	if opts.WorkerID == "" {
		opts.WorkerID = "api"
	}
	return &ttsVoiceProfileUsecase{
		repo:                 repo,
		provider:             provider,
		maxReferenceWAVBytes: opts.MaxReferenceWAVBytes,
		clock:                opts.Clock,
		operationLease:       opts.OperationLease,
		workerID:             opts.WorkerID,
	}
}

func (u *ttsVoiceProfileUsecase) Create(
	ctx context.Context,
	tenantID, actorID, idempotencyKey string,
	req domain.CreateTTSVoiceProfileRequest,
) (*domain.TTSVoiceProfile, bool, error) {
	tenantID = strings.TrimSpace(tenantID)
	actorID = strings.TrimSpace(actorID)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	req.Style = strings.TrimSpace(req.Style)
	if req.Style == "" {
		req.Style = "natural"
	}
	if tenantID == "" || actorID == "" {
		return nil, false, fmt.Errorf("%w: authenticated tenant and actor are required", domain.ErrValidation)
	}
	if idempotencyKey == "" || len(idempotencyKey) > 512 {
		return nil, false, fmt.Errorf("%w: a valid Idempotency-Key header is required", domain.ErrValidation)
	}
	if req.DisplayName == "" || utf8.RuneCountInString(req.DisplayName) > maxTTSVoiceDisplayNameRunes {
		return nil, false, fmt.Errorf("%w: display_name must contain 1-%d characters", domain.ErrValidation, maxTTSVoiceDisplayNameRunes)
	}
	if utf8.RuneCountInString(req.Style) > maxTTSVoiceStyleRunes {
		return nil, false, fmt.Errorf("%w: style exceeds %d characters", domain.ErrValidation, maxTTSVoiceStyleRunes)
	}
	profileKind := domain.TTSVoiceProfileKindCloned
	if req.Preset {
		profileKind = domain.TTSVoiceProfileKindPreset
		if len(req.ReferenceWAV) != 0 {
			return nil, false, fmt.Errorf("%w: preset profiles must not include reference audio", domain.ErrValidation)
		}
	} else if err := validateTTSVoiceReferenceWAV(req.ReferenceWAV, u.maxReferenceWAVBytes); err != nil {
		return nil, false, err
	}
	if u.repo == nil || u.provider == nil || !u.provider.Configured() {
		return nil, false, domain.ErrTTSVoiceProviderUnavailable
	}

	candidate := &domain.TTSVoiceProfile{
		TenantID:       tenantID,
		Provider:       domain.TTSVoiceProviderAIRuntimeV1,
		ProfileKind:    profileKind,
		DisplayName:    req.DisplayName,
		Style:          req.Style,
		Status:         domain.TTSVoiceProfileStatusProvisioning,
		IdempotencyKey: idempotencyKey,
		RequestHash:    hashTTSVoiceProfileRequest(req.DisplayName, req.Style, req.Preset, req.ReferenceWAV),
		CreatedBy:      actorID,
	}
	claim, err := u.repo.ClaimTTSVoiceProfile(ctx, candidate)
	if err != nil {
		return nil, false, err
	}
	if claim == nil || claim.Profile == nil {
		return nil, false, errors.New("TTS voice profile repository returned an empty claim")
	}
	if claim.Conflict {
		return nil, false, domain.ErrTTSVoiceProfileConflict
	}
	if claim.Pending {
		return nil, false, domain.ErrTTSVoiceProfilePending
	}
	if claim.Duplicate {
		return claim.Profile, true, nil
	}
	if !claim.Acquired {
		return nil, false, errors.New("TTS voice profile claim was not acquired")
	}
	if claim.Operation == nil {
		return nil, false, errors.New("TTS voice profile repository returned an empty operation")
	}
	now := u.clock()
	operation, err := u.repo.LeaseTTSVoiceProfileOperation(
		ctx,
		tenantID,
		claim.Profile.ID,
		u.workerID+":"+uuid.NewString(),
		now,
		now.Add(u.operationLease),
	)
	if err != nil {
		if errors.Is(err, domain.ErrTTSVoiceOperationLeaseLost) {
			return nil, false, domain.ErrTTSVoiceProfilePending
		}
		return nil, false, err
	}

	providerProfile, err := u.provider.CreateProfile(ctx, tenantID, TTSVoiceProviderCreateRequest{
		DisplayName:     req.DisplayName,
		Style:           req.Style,
		Preset:          req.Preset,
		ReferenceWAV:    req.ReferenceWAV,
		RequestIdentity: operation.ProviderRequestKey,
	})
	if err != nil {
		u.recordTTSVoiceCreateFailure(ctx, operation, req.Preset, err)
		return nil, false, err
	}
	if providerProfile == nil || strings.TrimSpace(providerProfile.ID) == "" ||
		providerProfile.ProfileKind != profileKind || providerProfile.DisplayName != req.DisplayName {
		providerProfileID := ""
		if providerProfile != nil {
			providerProfileID = strings.TrimSpace(providerProfile.ID)
		}
		cleanupCtx, cancel := ttsVoiceReconciliationContext(ctx)
		defer cancel()
		if providerProfileID != "" && u.provider.DeleteProfile(cleanupCtx, tenantID, providerProfileID) != nil {
			_ = u.repo.ReviewTTSVoiceProfileOperation(cleanupCtx, operation, providerProfileID, "provider_metadata_mismatch", u.clock())
		} else {
			_ = u.repo.FailTTSVoiceProfileOperation(cleanupCtx, operation, "provider_metadata_mismatch", u.clock())
		}
		return nil, false, fmt.Errorf("%w: provider returned inconsistent voice metadata", domain.ErrTTSVoiceProviderUnavailable)
	}
	completed, err := u.repo.CompleteTTSVoiceProfileOperation(ctx, operation, providerProfile.ID, u.clock())
	if err != nil {
		cleanupCtx, cancel := ttsVoiceReconciliationContext(ctx)
		defer cancel()
		// A database completion error can be an ambiguous commit. Deleting the
		// upstream profile here could orphan a locally committed active mapping,
		// so retain the known provider ID and verify it asynchronously.
		nextAttempt := u.clock().Add(ttsVoiceRetryBackoff(operation.AttemptCount, operation.ProviderRequestKey))
		_ = u.repo.RetryTTSVoiceProfileOperation(cleanupCtx, operation, providerProfile.ID, "activation_persist_unknown", nextAttempt)
		return nil, false, err
	}
	return completed, false, nil
}

func (u *ttsVoiceProfileUsecase) recordTTSVoiceCreateFailure(
	ctx context.Context,
	operation *domain.TTSVoiceProfileOperation,
	preset bool,
	providerErr error,
) {
	cleanupCtx, cancel := ttsVoiceReconciliationContext(ctx)
	defer cancel()
	errorCode := ttsVoiceProviderErrorCode(providerErr)
	if ttsVoiceProviderDefinitivelyRejected(providerErr) {
		_ = u.repo.FailTTSVoiceProfileOperation(cleanupCtx, operation, errorCode, u.clock())
		return
	}
	if preset {
		nextAttempt := u.clock().Add(ttsVoiceRetryBackoff(operation.AttemptCount, operation.ProviderRequestKey))
		_ = u.repo.RetryTTSVoiceProfileOperation(cleanupCtx, operation, "", errorCode, nextAttempt)
		return
	}
	_ = u.repo.ReviewTTSVoiceProfileOperation(cleanupCtx, operation, "", "clone_outcome_unknown_"+errorCode, u.clock())
}

func ttsVoiceProviderDefinitivelyRejected(err error) bool {
	var providerErr *TTSVoiceProviderError
	if !errors.As(err, &providerErr) {
		return false
	}
	status := providerErr.StatusCode
	return status >= 400 && status < 500 && status != 408 && status != 409 && status != 425 && status != 429
}

func ttsVoiceProviderErrorCode(err error) string {
	var providerErr *TTSVoiceProviderError
	if errors.As(err, &providerErr) && providerErr.StatusCode > 0 {
		return fmt.Sprintf("provider_http_%d", providerErr.StatusCode)
	}
	if errors.Is(err, context.Canceled) {
		return "provider_context_canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "provider_timeout"
	}
	return "provider_outcome_unknown"
}

func ttsVoiceReconciliationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

func ttsVoiceRetryBackoff(attempt int, requestKey string) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 10 {
		attempt = 10
	}
	base := 5 * time.Second * time.Duration(1<<(attempt-1))
	if base > 30*time.Minute {
		base = 30 * time.Minute
	}
	// Stable +/-20% jitter derived from the non-secret request identity avoids
	// synchronized retries while remaining deterministic across restarts.
	digest := sha256.Sum256([]byte(requestKey))
	jitterBasisPoints := int(digest[0])%4001 - 2000
	return base + time.Duration(int64(base)*int64(jitterBasisPoints)/10000)
}

func (u *ttsVoiceProfileUsecase) List(ctx context.Context, tenantID string) ([]*domain.TTSVoiceProfile, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant is required", domain.ErrValidation)
	}
	if u.repo == nil {
		return nil, domain.ErrTTSVoiceProviderUnavailable
	}
	return u.repo.ListTTSVoiceProfiles(ctx, tenantID)
}

func (u *ttsVoiceProfileUsecase) Delete(ctx context.Context, tenantID, profileID string) error {
	tenantID = strings.TrimSpace(tenantID)
	profileID = strings.TrimSpace(profileID)
	if tenantID == "" || profileID == "" {
		return fmt.Errorf("%w: tenant and voice profile are required", domain.ErrValidation)
	}
	if _, err := uuid.Parse(profileID); err != nil {
		return fmt.Errorf("%w: voice profile id must be a UUID", domain.ErrValidation)
	}
	if u.repo == nil || u.provider == nil || !u.provider.Configured() {
		return domain.ErrTTSVoiceProviderUnavailable
	}
	profile, err := u.repo.GetTTSVoiceProfile(ctx, tenantID, profileID)
	if err != nil {
		return err
	}
	if profile.Provider != domain.TTSVoiceProviderAIRuntimeV1 || profile.ProviderProfileID == "" {
		return domain.ErrTTSVoiceProviderUnavailable
	}
	if err := u.provider.DeleteProfile(ctx, tenantID, profile.ProviderProfileID); err != nil {
		return err
	}
	return u.repo.DeleteTTSVoiceProfile(ctx, tenantID, profileID, u.clock())
}

func hashTTSVoiceProfileRequest(displayName, style string, preset bool, wav []byte) string {
	hash := sha256.New()
	_, _ = hash.Write([]byte(strings.TrimSpace(displayName)))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write([]byte(strings.TrimSpace(style)))
	_, _ = hash.Write([]byte{0})
	if preset {
		_, _ = hash.Write([]byte{1})
	} else {
		_, _ = hash.Write([]byte{0})
	}
	_, _ = hash.Write(wav)
	return hex.EncodeToString(hash.Sum(nil))
}

func validateTTSVoiceReferenceWAV(wav []byte, maxBytes int64) error {
	if len(wav) == 0 {
		return domain.ErrTTSVoiceReferenceInvalid
	}
	if int64(len(wav)) > maxBytes {
		return domain.ErrTTSVoiceReferenceTooLarge
	}
	if len(wav) < 44 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		return domain.ErrTTSVoiceReferenceInvalid
	}
	riffEnd64 := uint64(binary.LittleEndian.Uint32(wav[4:8])) + 8
	if riffEnd64 < 44 || riffEnd64 > uint64(len(wav)) {
		return domain.ErrTTSVoiceReferenceInvalid
	}
	riffEnd := int(riffEnd64)
	var (
		formatFound bool
		dataFound   bool
		channels    uint16
		sampleRate  uint32
		byteRate    uint32
		blockAlign  uint16
		bits        uint16
		dataBytes   uint32
	)
	for offset := 12; offset+8 <= riffEnd; {
		chunkID := string(wav[offset : offset+4])
		chunkSize64 := uint64(binary.LittleEndian.Uint32(wav[offset+4 : offset+8]))
		start := offset + 8
		end64 := uint64(start) + chunkSize64
		if end64 > uint64(riffEnd) {
			return domain.ErrTTSVoiceReferenceInvalid
		}
		end := int(end64)
		chunkSize := int(chunkSize64)
		switch chunkID {
		case "fmt ":
			if chunkSize < 16 || binary.LittleEndian.Uint16(wav[start:start+2]) != 1 {
				return domain.ErrTTSVoiceReferenceInvalid
			}
			channels = binary.LittleEndian.Uint16(wav[start+2 : start+4])
			sampleRate = binary.LittleEndian.Uint32(wav[start+4 : start+8])
			byteRate = binary.LittleEndian.Uint32(wav[start+8 : start+12])
			blockAlign = binary.LittleEndian.Uint16(wav[start+12 : start+14])
			bits = binary.LittleEndian.Uint16(wav[start+14 : start+16])
			formatFound = true
		case "data":
			dataBytes = uint32(chunkSize)
			dataFound = true
		}
		offset = end
		if offset%2 != 0 {
			offset++
		}
	}
	if !formatFound || !dataFound || (channels != 1 && channels != 2) || blockAlign == 0 {
		return domain.ErrTTSVoiceReferenceInvalid
	}
	if _, ok := allowedTTSVoiceSampleRates[sampleRate]; !ok || sampleRate == 0 {
		return domain.ErrTTSVoiceReferenceInvalid
	}
	if _, ok := allowedTTSVoiceBitsPerSample[bits]; !ok {
		return domain.ErrTTSVoiceReferenceInvalid
	}
	expectedBlockAlign := uint32(channels) * uint32(bits/8)
	if expectedBlockAlign == 0 || uint32(blockAlign) != expectedBlockAlign ||
		uint64(byteRate) != uint64(sampleRate)*uint64(blockAlign) || dataBytes%uint32(blockAlign) != 0 {
		return domain.ErrTTSVoiceReferenceInvalid
	}
	frames := uint64(dataBytes) / uint64(blockAlign)
	if frames == 0 || frames > uint64(sampleRate)*maxTTSVoiceReferenceSeconds {
		return domain.ErrTTSVoiceReferenceInvalid
	}
	return nil
}

var _ domain.TTSVoiceProfileUsecase = (*ttsVoiceProfileUsecase)(nil)
