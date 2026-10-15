package usecase

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/facebookapi"
)

type FacebookLiveLifecycleAPI interface {
	CreateUnpublishedLiveVideo(context.Context, string, string, string, string) (*facebookapi.LiveVideo, error)
	GetLiveVideo(context.Context, string, string) (*facebookapi.LiveVideo, error)
	GetPageLiveVideo(context.Context, string, string, string) (*facebookapi.LiveVideo, error)
	PublishLiveVideo(context.Context, string, string) error
	EndLiveVideo(context.Context, string, string) error
}

type FacebookLiveConnectionProvider interface {
	GetConnection(context.Context, string, string) (*domain.PlatformConnection, error)
}

type FacebookLiveTokenProvider interface {
	EnsureAccessToken(context.Context, string, string, string, time.Duration) (string, error)
}

type FacebookLiveLifecycle struct {
	bindings    domain.FacebookLiveBindingRepository
	connections FacebookLiveConnectionProvider
	tokens      FacebookLiveTokenProvider
	api         FacebookLiveLifecycleAPI
	access      FacebookLiveAccessPolicy
	clock       Clock

	ingestSuffixes []string
	aiDisclosure   string
}

func NewFacebookLiveLifecycle(bindings domain.FacebookLiveBindingRepository, connections FacebookLiveConnectionProvider, tokens FacebookLiveTokenProvider, api FacebookLiveLifecycleAPI, access FacebookLiveAccessPolicy, clock Clock) *FacebookLiveLifecycle {
	if clock == nil {
		clock = realClock{}
	}
	return &FacebookLiveLifecycle{bindings: bindings, connections: connections, tokens: tokens, api: api, access: access, clock: clock}
}

// CreateOrVerifyBinding reserves the durable exactly-one boundary before any
// provider mutation. A transport-ambiguous result remains fenced until an
// operator-supported reconciliation resolves it; retry never calls create.
func (s *FacebookLiveLifecycle) CreateOrVerifyBinding(ctx context.Context, request domain.FacebookLiveBindingRequest, title, description string) (*domain.FacebookLiveBinding, error) {
	if s.bindings == nil || s.connections == nil || s.tokens == nil || s.api == nil {
		return nil, errors.New("facebook live lifecycle dependencies are incomplete")
	}
	binding, acquired, err := s.bindings.ReserveFacebookLiveBinding(ctx, request)
	if err != nil {
		return nil, err
	}
	if !acquired {
		return existingFacebookLiveBinding(binding)
	}
	connection, token, err := s.authorize(ctx, binding)
	if err != nil {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateFailed, binding.ProviderStatus)
		return nil, err
	}
	if existingID := strings.TrimSpace(request.ExistingLiveID); existingID != "" {
		live, err := s.api.GetPageLiveVideo(ctx, token, connection.ExternalAccountID, existingID)
		if err != nil {
			_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateFailed, "")
			return nil, fmt.Errorf("verify supplied Facebook live video: %w", err)
		}
		return s.completeUsableFacebookLiveBinding(ctx, binding, live, request.ActorID)
	}
	live, err := s.api.CreateUnpublishedLiveVideo(ctx, token, connection.ExternalAccountID, title, s.withAIDisclosure(description))
	if err != nil {
		if isDefinitiveFacebookProviderRejection(err) {
			_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateFailed, "")
		} else {
			_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, "")
		}
		return nil, fmt.Errorf("create Facebook live video: %w", err)
	}
	// The create response proves the ID but carries no status (real Graph
	// v26.0), so resolve authoritative state by ID. Once create succeeded a Live
	// may exist: any failure here stays fenced (never a blind re-create).
	if live == nil || strings.TrimSpace(live.ID) == "" {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, "")
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	verified, err := s.api.GetLiveVideo(ctx, token, live.ID)
	if err != nil || verified == nil || strings.TrimSpace(verified.ID) != strings.TrimSpace(live.ID) {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, "")
		return nil, domain.ErrFacebookLiveReconciliationRequired
	}
	// The follow-up GET may omit secure_stream_url; the create response (same,
	// ID-matched video) is the source of the destination. Never logged.
	if strings.TrimSpace(verified.SecureStreamURL) == "" {
		verified.SecureStreamURL = live.SecureStreamURL
	}
	return s.completeUsableFacebookLiveBinding(ctx, binding, verified, request.ActorID)
}

func (s *FacebookLiveLifecycle) completeUsableFacebookLiveBinding(ctx context.Context, binding *domain.FacebookLiveBinding, live *facebookapi.LiveVideo, actorID string) (*domain.FacebookLiveBinding, error) {
	if binding == nil || live == nil {
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	state, recognized := facebookLiveBindingStateForProviderStatus(live.Status)
	if !recognized {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if state == domain.FacebookLiveBindingStateEnded {
		// VOD is a verified but unusable result. Keep the exact provider status
		// and fence retries because a create may already have happened.
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateFailed, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if state != domain.FacebookLiveBindingStateBound && state != domain.FacebookLiveBindingStatePublished {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if strings.TrimSpace(live.ID) == "" || strings.TrimSpace(live.SecureStreamURL) == "" {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveDestinationMissing
	}
	// Hardening: the vaulted destination must be a Facebook rtmps ingest. A
	// rejected URL is never stored and fences the binding for reconciliation.
	if err := ValidateFacebookIngestURL(live.SecureStreamURL, s.ingestHostSuffixes()); err != nil {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveDestinationMissing
	}
	completed, err := s.bindings.CompleteFacebookLiveBinding(ctx, binding.ID, live.ID, live.SecureStreamURL, live.Status, state, actorID)
	if err != nil {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, fmt.Errorf("persist Facebook live binding: %w", err)
	}
	return completed, nil
}

func (s *FacebookLiveLifecycle) Status(ctx context.Context, tenantID, sessionID string) (*domain.FacebookLiveBinding, error) {
	binding, _, err := s.loadAuthorized(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	connection, token, err := s.authorize(ctx, binding)
	if err != nil {
		return nil, err
	}
	switch binding.State {
	case domain.FacebookLiveBindingStateReconciliationRequired:
		return nil, domain.ErrFacebookLiveReconciliationRequired
	case domain.FacebookLiveBindingStateCreating:
		return nil, domain.ErrFacebookLiveBindingInProgress
	case domain.FacebookLiveBindingStateFailed:
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	live, err := s.api.GetPageLiveVideo(ctx, token, connection.ExternalAccountID, binding.ExternalSessionID)
	if err != nil {
		return nil, fmt.Errorf("read Facebook live status: %w", err)
	}
	state, recognized := facebookLiveBindingStateForProviderStatus(live.Status)
	if !recognized {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	return s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, state, live.Status)
}

func (s *FacebookLiveLifecycle) Publish(ctx context.Context, tenantID, sessionID string) (*domain.FacebookLiveBinding, error) {
	binding, _, err := s.loadAuthorized(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if binding.State == domain.FacebookLiveBindingStateEnded {
		return binding, nil
	}
	connection, token, err := s.authorize(ctx, binding)
	if err != nil {
		return nil, err
	}
	live, err := s.api.GetPageLiveVideo(ctx, token, connection.ExternalAccountID, binding.ExternalSessionID)
	if err != nil {
		return nil, fmt.Errorf("verify Facebook live before publish: %w", err)
	}
	state, recognized := facebookLiveBindingStateForProviderStatus(live.Status)
	if !recognized {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if state == domain.FacebookLiveBindingStateEnded {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateEnded, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if state == domain.FacebookLiveBindingStatePublished {
		return s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStatePublished, live.Status)
	}
	if state != domain.FacebookLiveBindingStateBound {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if err := s.api.PublishLiveVideo(ctx, token, binding.ExternalSessionID); err != nil {
		return nil, fmt.Errorf("publish Facebook live: %w", err)
	}
	live, err = s.api.GetPageLiveVideo(ctx, token, connection.ExternalAccountID, binding.ExternalSessionID)
	if err != nil {
		return nil, fmt.Errorf("verify Facebook live publish result: %w", err)
	}
	state, recognized = facebookLiveBindingStateForProviderStatus(live.Status)
	if !recognized {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if state != domain.FacebookLiveBindingStatePublished {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, state, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	return s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, state, live.Status)
}

func (s *FacebookLiveLifecycle) End(ctx context.Context, tenantID, sessionID string) (*domain.FacebookLiveBinding, error) {
	binding, _, err := s.loadAuthorized(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if binding.State == domain.FacebookLiveBindingStateEnded {
		return binding, nil
	}
	connection, token, err := s.authorize(ctx, binding)
	if err != nil {
		return nil, err
	}
	live, err := s.api.GetPageLiveVideo(ctx, token, connection.ExternalAccountID, binding.ExternalSessionID)
	if err != nil {
		return nil, fmt.Errorf("verify Facebook live before end: %w", err)
	}
	state, recognized := endedAwareState(live.Status)
	if !recognized {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if state == domain.FacebookLiveBindingStateEnded {
		return s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateEnded, live.Status)
	}
	if state != domain.FacebookLiveBindingStateBound && state != domain.FacebookLiveBindingStatePublished {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, live.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if err := s.api.EndLiveVideo(ctx, token, binding.ExternalSessionID); err != nil {
		return nil, fmt.Errorf("end Facebook live: %w", err)
	}
	result, err := s.api.GetPageLiveVideo(ctx, token, connection.ExternalAccountID, binding.ExternalSessionID)
	if err != nil {
		return nil, fmt.Errorf("verify Facebook live end result: %w", err)
	}
	state, recognized = endedAwareState(result.Status)
	if !recognized {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, domain.FacebookLiveBindingStateReconciliationRequired, result.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	if state != domain.FacebookLiveBindingStateEnded {
		_, _ = s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, state, result.Status)
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	return s.bindings.MarkFacebookLiveBinding(ctx, binding.ID, state, result.Status)
}

func (s *FacebookLiveLifecycle) Resolve(ctx context.Context, tenantID, sessionID string) (*domain.FacebookLiveBinding, error) {
	binding, _, err := s.loadAuthorized(ctx, tenantID, sessionID)
	return binding, err
}

func (s *FacebookLiveLifecycle) loadAuthorized(ctx context.Context, tenantID, sessionID string) (*domain.FacebookLiveBinding, *domain.PlatformConnection, error) {
	if s.bindings == nil || s.connections == nil || s.tokens == nil || s.api == nil {
		return nil, nil, errors.New("facebook live lifecycle dependencies are incomplete")
	}
	binding, err := s.bindings.GetFacebookLiveBinding(ctx, strings.TrimSpace(tenantID), strings.TrimSpace(sessionID))
	if err != nil {
		return nil, nil, err
	}
	connection, err := s.connections.GetConnection(ctx, binding.TenantID, binding.PlatformConnectionID)
	if err != nil {
		return nil, nil, err
	}
	if connection.Platform != domain.PlatformFacebook || connection.ExternalAccountID != binding.PageID || connection.TenantID != binding.TenantID {
		return nil, nil, domain.ErrFacebookLiveBindingOwnership
	}
	return binding, connection, nil
}

func (s *FacebookLiveLifecycle) authorize(ctx context.Context, binding *domain.FacebookLiveBinding) (*domain.PlatformConnection, string, error) {
	connection, err := s.connections.GetConnection(ctx, binding.TenantID, binding.PlatformConnectionID)
	if err != nil {
		return nil, "", err
	}
	if connection.Platform != domain.PlatformFacebook || connection.ExternalAccountID != binding.PageID || connection.TenantID != binding.TenantID {
		return nil, "", domain.ErrFacebookLiveBindingOwnership
	}
	if err := s.access.Evaluate(connection, s.clock.Now()); err != nil {
		return nil, "", err
	}
	token, err := s.tokens.EnsureAccessToken(ctx, binding.TenantID, domain.PlatformFacebook, binding.PlatformConnectionID, 5*time.Minute)
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(token) == "" {
		return nil, "", domain.ErrFacebookLiveAccessDenied
	}
	return connection, token, nil
}

func existingFacebookLiveBinding(binding *domain.FacebookLiveBinding) (*domain.FacebookLiveBinding, error) {
	if binding == nil {
		return nil, domain.ErrFacebookLiveBindingNotFound
	}
	switch binding.State {
	case domain.FacebookLiveBindingStateBound, domain.FacebookLiveBindingStatePublished, domain.FacebookLiveBindingStateEnded:
		return binding, nil
	case domain.FacebookLiveBindingStateReconciliationRequired:
		return nil, domain.ErrFacebookLiveReconciliationRequired
	case domain.FacebookLiveBindingStateCreating:
		return nil, domain.ErrFacebookLiveBindingInProgress
	default:
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
}

func isDefinitiveFacebookProviderRejection(err error) bool {
	var providerError *facebookapi.APIError
	if !errors.As(err, &providerError) || providerError.StatusCode < 400 || providerError.StatusCode >= 500 {
		return false
	}
	// A request timeout or a provider-declared transient response can arrive
	// after Facebook accepted the mutation. They must remain fenced rather than
	// authorizing a blind second create.
	return providerError.StatusCode != http.StatusRequestTimeout && !providerError.Transient
}

// endedAwareState is the status mapping for End only: Facebook reports LIVE_STOPPED once a Live has been
// stopped, which is an ended Live there. Create and publish keep the stricter mapping, where an
// unrecognised status must still fence the binding for reconciliation.
func endedAwareState(providerStatus string) (string, bool) {
	if strings.EqualFold(strings.TrimSpace(providerStatus), "LIVE_STOPPED") {
		return domain.FacebookLiveBindingStateEnded, true
	}
	return facebookLiveBindingStateForProviderStatus(providerStatus)
}

func facebookLiveBindingStateForProviderStatus(providerStatus string) (string, bool) {
	switch strings.ToUpper(strings.TrimSpace(providerStatus)) {
	case "UNPUBLISHED", "SCHEDULED":
		return domain.FacebookLiveBindingStateBound, true
	case "LIVE", "LIVE_NOW":
		return domain.FacebookLiveBindingStatePublished, true
	case "VOD":
		return domain.FacebookLiveBindingStateEnded, true
	default:
		return "", false
	}
}
