package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/facebookapi"
)

func TestFacebookLiveLifecycleRejectsWrongPageAndCrossTenantConnection(t *testing.T) {
	service, repo, api := newTestFacebookLiveLifecycle()
	_, err := service.CreateOrVerifyBinding(context.Background(), domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "wrong-page"}, "title", "")
	if !errors.Is(err, domain.ErrFacebookLiveBindingOwnership) {
		t.Fatalf("wrong page error = %v", err)
	}
	_, err = service.CreateOrVerifyBinding(context.Background(), domain.FacebookLiveBindingRequest{TenantID: "tenant-b", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}, "title", "")
	if !errors.Is(err, domain.ErrFacebookLiveBindingOwnership) {
		t.Fatalf("cross tenant error = %v", err)
	}
	if repo.binding != nil || api.createCalls != 0 {
		t.Fatal("rejected request must not reserve or create a provider live")
	}
}

func TestFacebookLiveLifecycleDuplicateAndConcurrentCreateUseOneBinding(t *testing.T) {
	service, _, api := newTestFacebookLiveLifecycle()
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	first, err := service.CreateOrVerifyBinding(context.Background(), request, "title", "description")
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.CreateOrVerifyBinding(context.Background(), request, "title", "description")
	if err != nil {
		t.Fatal(err)
	}
	if first.ExternalSessionID != second.ExternalSessionID || first.DestinationID != second.DestinationID || api.createCalls != 1 {
		t.Fatalf("duplicate binding = %#v %#v creates=%d", first, second, api.createCalls)
	}

	concurrent, _, concurrentAPI := newTestFacebookLiveLifecycle()
	var wg sync.WaitGroup
	results := make(chan *domain.FacebookLiveBinding, 24)
	errs := make(chan error, 24)
	for range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := concurrent.CreateOrVerifyBinding(context.Background(), request, "title", "description")
			if err != nil {
				errs <- err
				return
			}
			results <- result
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for result := range results {
		if result.ExternalSessionID != "live-a" {
			t.Fatalf("unexpected concurrent external id %q", result.ExternalSessionID)
		}
	}
	for err := range errs {
		if !errors.Is(err, domain.ErrFacebookLiveBindingInProgress) {
			t.Fatalf("unexpected concurrent error: %v", err)
		}
	}
	if concurrentAPI.createCalls != 1 {
		t.Fatalf("concurrent creates = %d, want 1", concurrentAPI.createCalls)
	}
}

func TestFacebookLiveLifecycleTimeoutAndUnreconcilableAmbiguityFailClosed(t *testing.T) {
	service, repo, api := newTestFacebookLiveLifecycle()
	api.createErr = context.DeadlineExceeded
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); err == nil {
		t.Fatal("timeout must fail")
	}
	if repo.binding.State != domain.FacebookLiveBindingStateReconciliationRequired {
		t.Fatalf("timeout state = %q", repo.binding.State)
	}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); !errors.Is(err, domain.ErrFacebookLiveReconciliationRequired) {
		t.Fatalf("retry error = %v", err)
	}
	if api.createCalls != 1 {
		t.Fatalf("ambiguous retry created %d lives", api.createCalls)
	}
}

func TestFacebookLiveLifecycleAmbiguousProvider4xxNeverRetriesCreate(t *testing.T) {
	for name, createErr := range map[string]error{
		"request_timeout":    &facebookapi.APIError{StatusCode: http.StatusRequestTimeout},
		"provider_transient": &facebookapi.APIError{StatusCode: http.StatusBadRequest, Transient: true},
	} {
		t.Run(name, func(t *testing.T) {
			service, repo, api := newTestFacebookLiveLifecycle()
			api.createErr = createErr
			request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}

			if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); err == nil {
				t.Fatal("ambiguous provider result must fail closed")
			}
			if repo.binding == nil || repo.binding.State != domain.FacebookLiveBindingStateReconciliationRequired {
				t.Fatalf("ambiguous provider state = %#v", repo.binding)
			}
			if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); !errors.Is(err, domain.ErrFacebookLiveReconciliationRequired) {
				t.Fatalf("retry error = %v", err)
			}
			if api.createCalls != 1 {
				t.Fatalf("ambiguous provider retry created %d Live Videos, want 1", api.createCalls)
			}
			if repo.binding.State != domain.FacebookLiveBindingStateReconciliationRequired {
				t.Fatalf("retry changed fail-closed state to %q", repo.binding.State)
			}
		})
	}
}

func TestFacebookLiveLifecycleRejectsEndedOrUnknownResultBeforeBindingCompletion(t *testing.T) {
	for _, test := range []struct {
		name           string
		status         string
		existingLiveID string
		wantState      string
	}{
		{name: "created_vod", status: "VOD", wantState: domain.FacebookLiveBindingStateFailed},
		{name: "supplied_vod", status: "VOD", existingLiveID: "live-a", wantState: domain.FacebookLiveBindingStateFailed},
		{name: "created_unknown", status: "UNKNOWN_PROVIDER_STATE", wantState: domain.FacebookLiveBindingStateReconciliationRequired},
		{name: "supplied_unknown", status: "UNKNOWN_PROVIDER_STATE", existingLiveID: "live-a", wantState: domain.FacebookLiveBindingStateReconciliationRequired},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, repo, api := newTestFacebookLiveLifecycle()
			api.live.Status = test.status
			request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a", ExistingLiveID: test.existingLiveID}

			binding, err := service.CreateOrVerifyBinding(context.Background(), request, "title", "")
			if binding != nil || !errors.Is(err, domain.ErrFacebookLiveProviderStateIncompatible) {
				t.Fatalf("CreateOrVerifyBinding() = %#v, %v; want no usable binding and provider-state error", binding, err)
			}
			if repo.binding == nil || repo.binding.State != test.wantState {
				t.Fatalf("stored state = %#v, want %q", repo.binding, test.wantState)
			}
			if repo.destinationURL != "" || repo.binding.DestinationID != "" || repo.binding.ExternalSessionID != "" {
				t.Fatalf("unusable provider result must not persist a destination or usable binding: %#v", repo.binding)
			}
			if wantCalls := map[bool]int{true: 0, false: 1}[test.existingLiveID != ""]; api.createCalls != wantCalls {
				t.Fatalf("provider create calls = %d, want %d", api.createCalls, wantCalls)
			}
			if test.name == "created_vod" {
				if _, retryErr := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); !errors.Is(retryErr, domain.ErrFacebookLiveReconciliationRequired) {
					t.Fatalf("VOD retry error = %v", retryErr)
				}
				if api.createCalls != 1 {
					t.Fatalf("VOD retry created %d Live Videos, want 1", api.createCalls)
				}
			}
		})
	}
}

func TestFacebookLiveLifecyclePersistsSupportedProviderLiveState(t *testing.T) {
	service, repo, api := newTestFacebookLiveLifecycle()
	api.live.Status = "LIVE"
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a", ExistingLiveID: "live-a"}

	binding, err := service.CreateOrVerifyBinding(context.Background(), request, "title", "")
	if err != nil {
		t.Fatal(err)
	}
	if binding.State != domain.FacebookLiveBindingStatePublished || binding.ProviderStatus != "LIVE" {
		t.Fatalf("supported provider Live = %#v", binding)
	}
	if repo.destinationURL == "" || binding.DestinationID == "" || binding.ExternalSessionID != "live-a" {
		t.Fatalf("supported provider Live did not complete securely: %#v", binding)
	}
}

func TestFacebookLiveLifecycleRequiresProviderVerifiedExistingLiveAndDestination(t *testing.T) {
	service, repo, api := newTestFacebookLiveLifecycle()
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a", ExistingLiveID: "live-a"}
	bound, err := service.CreateOrVerifyBinding(context.Background(), request, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if bound.ExternalSessionID != "live-a" || bound.DestinationID == "" || api.createCalls != 0 {
		t.Fatalf("existing binding = %#v creates=%d", bound, api.createCalls)
	}
	if _, err := service.Resolve(context.Background(), "tenant-a", "session-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := json.Marshal(bound); err != nil {
		t.Fatal(err)
	}
	if repo.destinationURL == "" || bound.DestinationID == repo.destinationURL {
		t.Fatal("destination reference must not expose stored URL")
	}

	service, _, api = newTestFacebookLiveLifecycle()
	api.pageID = "other-page"
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "", ""); err == nil {
		t.Fatal("existing live from wrong page must reject")
	}
}

func TestFacebookLiveLifecycleStatusPublishEndAndStaleVODAreTruthful(t *testing.T) {
	service, _, api := newTestFacebookLiveLifecycle()
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); err != nil {
		t.Fatal(err)
	}
	status, err := service.Status(context.Background(), "tenant-a", "session-a")
	if err != nil || status.ProviderStatus != "UNPUBLISHED" {
		t.Fatalf("status = %#v, %v", status, err)
	}
	published, err := service.Publish(context.Background(), "tenant-a", "session-a")
	if err != nil || published.State != domain.FacebookLiveBindingStatePublished || published.ProviderStatus != "LIVE_NOW" {
		t.Fatalf("publish = %#v, %v", published, err)
	}
	ended, err := service.End(context.Background(), "tenant-a", "session-a")
	if err != nil || ended.State != domain.FacebookLiveBindingStateEnded || ended.ProviderStatus != "VOD" || api.endCalls != 1 {
		t.Fatalf("end = %#v, %v calls=%d", ended, err, api.endCalls)
	}
	retry, err := service.End(context.Background(), "tenant-a", "session-a")
	if err != nil || retry.State != domain.FacebookLiveBindingStateEnded || api.endCalls != 1 {
		t.Fatalf("end retry = %#v, %v calls=%d", retry, err, api.endCalls)
	}
	if _, err := service.Publish(context.Background(), "tenant-a", "session-a"); err != nil {
		t.Fatalf("ended publish should be idempotently terminal: %v", err)
	}
}

func TestFacebookLiveLifecycleUnknownProviderStatusNeverClaimsPublished(t *testing.T) {
	service, repo, api := newTestFacebookLiveLifecycle()
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	api.live.Status = "UNKNOWN_PROVIDER_STATE"
	api.mu.Unlock()
	if _, err := service.Status(context.Background(), "tenant-a", "session-a"); !errors.Is(err, domain.ErrFacebookLiveProviderStateIncompatible) {
		t.Fatalf("unknown status error = %v", err)
	}
	if repo.binding.State != domain.FacebookLiveBindingStateReconciliationRequired {
		t.Fatalf("unknown status state = %q", repo.binding.State)
	}
}

func TestFacebookLiveLifecycleRequiresProviderVerifiedPublishState(t *testing.T) {
	service, repo, api := newTestFacebookLiveLifecycle()
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	api.publishResultStatus = "UNPUBLISHED"
	api.mu.Unlock()
	if _, err := service.Publish(context.Background(), "tenant-a", "session-a"); !errors.Is(err, domain.ErrFacebookLiveProviderStateIncompatible) {
		t.Fatalf("unverified publish error = %v", err)
	}
	if repo.binding.State != domain.FacebookLiveBindingStateBound {
		t.Fatalf("unverified publish state = %q", repo.binding.State)
	}
}

func TestFacebookLiveLifecycleDoesNotLookupProviderBeforeCanonicalLiveIDExists(t *testing.T) {
	service, repo, api := newTestFacebookLiveLifecycle()
	repo.binding = &domain.FacebookLiveBinding{ID: "binding-a", TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a", State: domain.FacebookLiveBindingStateCreating}
	if _, err := service.Status(context.Background(), "tenant-a", "session-a"); !errors.Is(err, domain.ErrFacebookLiveBindingInProgress) {
		t.Fatalf("creating status error = %v", err)
	}
	if api.createCalls != 0 {
		t.Fatalf("creating status made provider mutation: %d", api.createCalls)
	}
}

func TestFacebookLiveLifecycleMissingDestinationAndSecretNonExposure(t *testing.T) {
	service, repo, api := newTestFacebookLiveLifecycle()
	api.live.SecureStreamURL = ""
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); !errors.Is(err, domain.ErrFacebookLiveDestinationMissing) {
		t.Fatalf("missing destination error = %v", err)
	}
	if repo.binding.State != domain.FacebookLiveBindingStateReconciliationRequired {
		t.Fatalf("missing destination state = %q", repo.binding.State)
	}

	service, _, _ = newTestFacebookLiveLifecycle()
	bound, err := service.CreateOrVerifyBinding(context.Background(), request, "title", "")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(bound)
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) == "" || containsSecret(string(payload)) {
		t.Fatalf("binding leaked provider secret: %s", payload)
	}
}

func containsSecret(value string) bool {
	return len(value) > 0 && (contains(value, "rtmps://") || contains(value, "stream-key"))
}
func contains(value, token string) bool {
	for i := 0; i+len(token) <= len(value); i++ {
		if value[i:i+len(token)] == token {
			return true
		}
	}
	return false
}

type fakeFacebookLiveBindingRepository struct {
	mu             sync.Mutex
	binding        *domain.FacebookLiveBinding
	destinationURL string
}

func (r *fakeFacebookLiveBindingRepository) ReserveFacebookLiveBinding(_ context.Context, request domain.FacebookLiveBindingRequest) (*domain.FacebookLiveBinding, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if request.TenantID != "tenant-a" || request.SessionID != "session-a" || request.PlatformConnectionID != "connection-a" || request.PageID != "page-a" {
		return nil, false, domain.ErrFacebookLiveBindingOwnership
	}
	if r.binding == nil {
		r.binding = &domain.FacebookLiveBinding{ID: "binding-a", TenantID: request.TenantID, SessionID: request.SessionID, PlatformConnectionID: request.PlatformConnectionID, PageID: request.PageID, State: domain.FacebookLiveBindingStateCreating}
		return cloneFacebookLiveBinding(r.binding), true, nil
	}
	if r.binding.State == domain.FacebookLiveBindingStateFailed {
		if strings.EqualFold(r.binding.ProviderStatus, "VOD") {
			return nil, false, domain.ErrFacebookLiveReconciliationRequired
		}
		r.binding.State = domain.FacebookLiveBindingStateCreating
		return cloneFacebookLiveBinding(r.binding), true, nil
	}
	return cloneFacebookLiveBinding(r.binding), false, nil
}
func (r *fakeFacebookLiveBindingRepository) GetFacebookLiveBinding(_ context.Context, tenantID, sessionID string) (*domain.FacebookLiveBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.binding == nil || tenantID != r.binding.TenantID || sessionID != r.binding.SessionID {
		return nil, domain.ErrFacebookLiveBindingNotFound
	}
	return cloneFacebookLiveBinding(r.binding), nil
}
func (r *fakeFacebookLiveBindingRepository) CompleteFacebookLiveBinding(_ context.Context, bindingID, externalID, destinationURL, providerStatus, state, _ string) (*domain.FacebookLiveBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.binding == nil || r.binding.ID != bindingID || r.binding.State != domain.FacebookLiveBindingStateCreating || (state != domain.FacebookLiveBindingStateBound && state != domain.FacebookLiveBindingStatePublished) {
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	r.binding.ExternalSessionID, r.binding.DestinationID, r.binding.ProviderStatus, r.binding.State, r.destinationURL = externalID, "destination-a", providerStatus, state, destinationURL
	return cloneFacebookLiveBinding(r.binding), nil
}
func (r *fakeFacebookLiveBindingRepository) MarkFacebookLiveBinding(_ context.Context, bindingID, state, providerStatus string) (*domain.FacebookLiveBinding, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.binding == nil || r.binding.ID != bindingID {
		return nil, domain.ErrFacebookLiveBindingNotFound
	}
	r.binding.State = state
	if providerStatus != "" {
		r.binding.ProviderStatus = providerStatus
	}
	return cloneFacebookLiveBinding(r.binding), nil
}
func cloneFacebookLiveBinding(binding *domain.FacebookLiveBinding) *domain.FacebookLiveBinding {
	copy := *binding
	return &copy
}

type fakeFacebookLifecycleAPI struct {
	mu                  sync.Mutex
	pageID              string
	live                facebookapi.LiveVideo
	createErr           error
	createCalls         int
	publishResultStatus string
	endCalls            int
	createNoStatus      bool  // real Graph: create response omits status
	getErr              error // GetLiveVideo failure
	getOverride         *facebookapi.LiveVideo
}

func (a *fakeFacebookLifecycleAPI) CreateUnpublishedLiveVideo(_ context.Context, _ string, pageID, _, _ string) (*facebookapi.LiveVideo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.createCalls++
	if a.createErr != nil {
		return nil, a.createErr
	}
	if pageID != a.pageID {
		return nil, facebookapi.ErrLiveVideoNotFound
	}
	created := cloneLiveVideo(a.live)
	if a.createNoStatus {
		created.Status = ""
	}
	return created, nil
}
func (a *fakeFacebookLifecycleAPI) GetLiveVideo(_ context.Context, _ string, liveID string) (*facebookapi.LiveVideo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.getErr != nil {
		return nil, a.getErr
	}
	if a.getOverride != nil {
		return cloneLiveVideo(*a.getOverride), nil
	}
	if liveID != a.live.ID {
		return nil, facebookapi.ErrLiveVideoNotFound
	}
	return cloneLiveVideo(a.live), nil
}
func (a *fakeFacebookLifecycleAPI) GetPageLiveVideo(_ context.Context, _ string, pageID, liveID string) (*facebookapi.LiveVideo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if pageID != a.pageID || liveID != a.live.ID {
		return nil, facebookapi.ErrLiveVideoNotFound
	}
	return cloneLiveVideo(a.live), nil
}
func (a *fakeFacebookLifecycleAPI) PublishLiveVideo(_ context.Context, _ string, liveID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if liveID != a.live.ID {
		return facebookapi.ErrLiveVideoNotFound
	}
	if a.publishResultStatus != "" {
		a.live.Status = a.publishResultStatus
	} else {
		a.live.Status = "LIVE_NOW"
	}
	return nil
}
func (a *fakeFacebookLifecycleAPI) EndLiveVideo(_ context.Context, _ string, liveID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if liveID != a.live.ID {
		return facebookapi.ErrLiveVideoNotFound
	}
	a.endCalls++
	a.live.Status = "VOD"
	return nil
}
func cloneLiveVideo(live facebookapi.LiveVideo) *facebookapi.LiveVideo { copy := live; return &copy }

type fakeFacebookLiveConnections struct{ connection *domain.PlatformConnection }

func (c *fakeFacebookLiveConnections) GetConnection(_ context.Context, tenantID, connectionID string) (*domain.PlatformConnection, error) {
	if tenantID != c.connection.TenantID || connectionID != c.connection.ID {
		return nil, domain.ErrConnectionNotFound
	}
	copy := *c.connection
	return &copy, nil
}
func (c *fakeFacebookLiveConnections) EnsureAccessToken(_ context.Context, _, _, _ string, _ time.Duration) (string, error) {
	return "page-token", nil
}

func newTestFacebookLiveLifecycle() (*FacebookLiveLifecycle, *fakeFacebookLiveBindingRepository, *fakeFacebookLifecycleAPI) {
	now := time.Now().UTC()
	connection := &domain.PlatformConnection{ID: "connection-a", TenantID: "tenant-a", Platform: domain.PlatformFacebook, ExternalAccountID: "page-a", Status: domain.ConnectionStatusActive, TokenExpiresAt: ptrTime(now.Add(time.Hour)), Metadata: map[string]any{"facebook_authorization": map[string]any{"source": "graph_user_permissions", "checked_at": now.Format(time.RFC3339), "permissions": map[string]any{"pages_manage_posts": "granted"}}}}
	policy := NewFacebookLiveAccessPolicy(FacebookLiveAccessPolicyConfig{Mode: "DEVELOPMENT_TEST", AppID: "app-a", Environment: "test", RequiredPermissions: []string{"pages_manage_posts"}, DevelopmentAllowlist: []FacebookDevelopmentAsset{{TenantID: "tenant-a", ConnectionID: "connection-a", PageID: "page-a", AppID: "app-a", Environment: "test"}}})
	repo := &fakeFacebookLiveBindingRepository{}
	api := &fakeFacebookLifecycleAPI{pageID: "page-a", live: facebookapi.LiveVideo{ID: "live-a", Status: "UNPUBLISHED", SecureStreamURL: "rtmps://live-api-s.facebook.com:443/rtmp/opaque"}}
	return NewFacebookLiveLifecycle(repo, &fakeFacebookLiveConnections{connection: connection}, &fakeFacebookLiveConnections{connection: connection}, api, policy, facebookLiveTestClock{now: now}), repo, api
}
func ptrTime(value time.Time) *time.Time { return &value }

type facebookLiveTestClock struct{ now time.Time }

func (c facebookLiveTestClock) Now() time.Time { return c.now }

func TestFacebookLiveLifecycleRealGraphCreateWithoutStatusResolvesByID(t *testing.T) {
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	t.Run("bound", func(t *testing.T) {
		service, _, api := newTestFacebookLiveLifecycle()
		api.createNoStatus = true
		binding, err := service.CreateOrVerifyBinding(context.Background(), request, "title", "")
		if err != nil || binding.State != domain.FacebookLiveBindingStateBound {
			t.Fatalf("binding = %#v, %v", binding, err)
		}
	})
	t.Run("create_without_id", func(t *testing.T) {
		service, repo, api := newTestFacebookLiveLifecycle()
		api.live.ID = ""
		if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); err == nil || repo.binding.State != domain.FacebookLiveBindingStateReconciliationRequired {
			t.Fatalf("err = %v binding = %#v", err, repo.binding)
		}
	})
	for name, getErr := range map[string]error{
		"followup_ambiguous":  &facebookapi.APIError{StatusCode: http.StatusBadGateway, Transient: true},
		"followup_definitive": &facebookapi.APIError{StatusCode: http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			service, repo, api := newTestFacebookLiveLifecycle()
			api.createNoStatus = true
			api.getErr = getErr
			if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); !errors.Is(err, domain.ErrFacebookLiveReconciliationRequired) {
				t.Fatalf("err = %v", err)
			}
			if repo.binding.State != domain.FacebookLiveBindingStateReconciliationRequired {
				t.Fatalf("state = %q", repo.binding.State)
			}
			if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); !errors.Is(err, domain.ErrFacebookLiveReconciliationRequired) || api.createCalls != 1 {
				t.Fatalf("retry err = %v creates = %d", err, api.createCalls)
			}
		})
	}
}

func TestFacebookLiveLifecycleExistingLiveNotFoundFailsBinding(t *testing.T) {
	service, repo, _ := newTestFacebookLiveLifecycle()
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a", ExistingLiveID: "nope"}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "", ""); !errors.Is(err, facebookapi.ErrLiveVideoNotFound) || repo.binding.State != domain.FacebookLiveBindingStateFailed {
		t.Fatalf("err = %v binding = %#v", err, repo.binding)
	}
}

func TestFacebookLiveLifecycleCreateFollowUpResultHandling(t *testing.T) {
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	const createURL = "rtmps://live-api-s.facebook.com:443/rtmp/opaque"
	for _, test := range []struct {
		name       string
		got        facebookapi.LiveVideo
		wantState  string
		wantErr    error
		wantStored string
	}{
		{"get_omits_url_uses_create_url", facebookapi.LiveVideo{ID: "live-a", Status: "UNPUBLISHED"}, domain.FacebookLiveBindingStateBound, nil, createURL},
		{"live_now_published", facebookapi.LiveVideo{ID: "live-a", Status: "LIVE_NOW", SecureStreamURL: createURL}, domain.FacebookLiveBindingStatePublished, nil, createURL},
		{"live_published", facebookapi.LiveVideo{ID: "live-a", Status: "LIVE", SecureStreamURL: createURL}, domain.FacebookLiveBindingStatePublished, nil, createURL},
		{"vod_failed", facebookapi.LiveVideo{ID: "live-a", Status: "VOD", SecureStreamURL: createURL}, domain.FacebookLiveBindingStateFailed, domain.ErrFacebookLiveProviderStateIncompatible, ""},
		{"empty_status_fenced", facebookapi.LiveVideo{ID: "live-a", SecureStreamURL: createURL}, domain.FacebookLiveBindingStateReconciliationRequired, domain.ErrFacebookLiveProviderStateIncompatible, ""},
		{"unknown_status_fenced", facebookapi.LiveVideo{ID: "live-a", Status: "WEIRD", SecureStreamURL: createURL}, domain.FacebookLiveBindingStateReconciliationRequired, domain.ErrFacebookLiveProviderStateIncompatible, ""},
		{"mismatched_id_fenced", facebookapi.LiveVideo{ID: "live-other", Status: "UNPUBLISHED", SecureStreamURL: createURL}, domain.FacebookLiveBindingStateReconciliationRequired, domain.ErrFacebookLiveReconciliationRequired, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, repo, api := newTestFacebookLiveLifecycle()
			api.createNoStatus = true
			got := test.got
			api.getOverride = &got
			_, err := service.CreateOrVerifyBinding(context.Background(), request, "title", "")
			if test.wantErr == nil && err != nil || test.wantErr != nil && !errors.Is(err, test.wantErr) {
				t.Fatalf("err = %v, want %v", err, test.wantErr)
			}
			if repo.binding.State != test.wantState || repo.destinationURL != test.wantStored {
				t.Fatalf("state = %q stored-destination-set = %v", repo.binding.State, repo.destinationURL != "")
			}
		})
	}
}

func TestLiveStoppedEndsOnlyThroughEnd(t *testing.T) {
	if state, ok := endedAwareState("LIVE_STOPPED"); !ok || state != domain.FacebookLiveBindingStateEnded {
		t.Fatalf("End mapping: %q ok=%v", state, ok)
	}
	if _, ok := facebookLiveBindingStateForProviderStatus("LIVE_STOPPED"); ok {
		t.Fatal("create/publish mapping must keep fencing unrecognised LIVE_STOPPED")
	}
}
