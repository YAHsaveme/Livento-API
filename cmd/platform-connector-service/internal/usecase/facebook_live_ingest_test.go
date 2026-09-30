package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/facebookapi"
)

func TestValidateFacebookIngestURL(t *testing.T) {
	suffixes := DefaultFacebookIngestHostSuffixes
	for _, ok := range []string{
		"rtmps://live-api-s.facebook.com:443/rtmp/KEY",
		"rtmps://LIVE-API-S.Facebook.com./rtmp/KEY",
		"rtmps://facebook.com/rtmp/KEY",
	} {
		if err := ValidateFacebookIngestURL(ok, suffixes); err != nil {
			t.Errorf("rejected %q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"rtmp://live-api-s.facebook.com/rtmp/KEY",        // not rtmps
		"rtmps://evil.example/rtmp/KEY",                  // foreign host
		"rtmps://notfacebook.com/rtmp/KEY",               // suffix must match on a label boundary
		"rtmps://facebook.com.evil.example/rtmp/KEY",     // suffix trick
		"rtmps://127.0.0.1/rtmp/KEY",                     // IP
		"rtmps://[::1]/rtmp/KEY",                         // IPv6
		"rtmps://localhost/rtmp/KEY",                     // localhost
		"rtmps://user:pw@live-api-s.facebook.com/rtmp/K", // userinfo
		"rtmps://live-api-s.facebook.com/rtmp/K#frag",    // fragment
		"https://live-api-s.facebook.com/rtmp/K",         // wrong scheme
		"",                                               // empty
	} {
		if err := ValidateFacebookIngestURL(bad, suffixes); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if err := ValidateFacebookIngestURL("rtmps://ingest.custom.test/rtmp/K", []string{"custom.test"}); err != nil {
		t.Errorf("configured suffix rejected: %v", err)
	}
}

func TestFacebookLiveBindingNeverStoresARejectedURLAndFencesForReconciliation(t *testing.T) {
	for _, bad := range []string{"rtmp://live-api-s.facebook.com/x", "rtmps://evil.example/x", "rtmps://10.0.0.1/x", "rtmps://localhost/x", "rtmps://u:p@live-api-s.facebook.com/x"} {
		service, repo, api := newTestFacebookLiveLifecycle()
		api.live.SecureStreamURL = bad
		request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
		if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); !errors.Is(err, domain.ErrFacebookLiveDestinationMissing) {
			t.Fatalf("%q: err = %v", bad, err)
		}
		if repo.destinationURL != "" {
			t.Fatalf("%q was stored", bad)
		}
		if repo.binding.State != domain.FacebookLiveBindingStateReconciliationRequired || repo.binding.DestinationID != "" {
			t.Fatalf("%q: binding = %+v", bad, repo.binding)
		}
	}
	// The same rules apply when an existing Live is supplied.
	service, repo, api := newTestFacebookLiveLifecycle()
	api.live.SecureStreamURL = "rtmps://evil.example/x"
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a", ExistingLiveID: "live-a"}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); err == nil || repo.destinationURL != "" {
		t.Fatalf("existing live err=%v stored=%q", err, repo.destinationURL)
	}
}

type disclosureAPI struct {
	*fakeFacebookLifecycleAPI
	description string
	health      facebookapi.LiveVideoHealth
	healthCalls int
}

func (a *disclosureAPI) CreateUnpublishedLiveVideo(ctx context.Context, token, pageID, title, description string) (*facebookapi.LiveVideo, error) {
	a.description = description
	return a.fakeFacebookLifecycleAPI.CreateUnpublishedLiveVideo(ctx, token, pageID, title, description)
}

func (a *disclosureAPI) GetLiveVideoHealth(context.Context, string, string) (*facebookapi.LiveVideoHealth, error) {
	a.healthCalls++
	h := a.health
	return &h, nil
}

func newDisclosureLifecycle() (*FacebookLiveLifecycle, *disclosureAPI, *fakeFacebookLiveBindingRepository) {
	service, repo, base := newTestFacebookLiveLifecycle()
	api := &disclosureAPI{fakeFacebookLifecycleAPI: base, health: facebookapi.LiveVideoHealth{ID: "live-a", Status: "UNPUBLISHED", StreamHealth: "good"}}
	service.api = api
	return service, api, repo
}

func TestFacebookLiveCreateAppendsServerOwnedAIDisclosureOnce(t *testing.T) {
	service, api, _ := newDisclosureLifecycle()
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", "Sale tonight"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(api.description, "Sale tonight") || !strings.Contains(api.description, DefaultAIDisclosureText) {
		t.Fatalf("description = %q", api.description)
	}
	if service.withAIDisclosure(api.description) != api.description {
		t.Fatal("disclosure appended twice")
	}
	if got := service.withAIDisclosure(""); got != DefaultAIDisclosureText {
		t.Fatalf("empty description = %q", got)
	}
	service.WithIngestPolicy(nil, "AI host")
	if got := service.withAIDisclosure("x"); !strings.HasSuffix(got, "AI host") {
		t.Fatalf("custom text = %q", got)
	}
}

func TestFacebookLiveHealthIsOwnershipCheckedAndUrlFree(t *testing.T) {
	service, api, _ := newDisclosureLifecycle()
	request := domain.FacebookLiveBindingRequest{TenantID: "tenant-a", SessionID: "session-a", PlatformConnectionID: "connection-a", PageID: "page-a"}
	if _, err := service.CreateOrVerifyBinding(context.Background(), request, "title", ""); err != nil {
		t.Fatal(err)
	}
	health, err := service.LiveHealth(context.Background(), "tenant-a", "session-a")
	if err != nil || health.StreamHealth != "good" || api.healthCalls != 1 {
		t.Fatalf("health=%+v err=%v", health, err)
	}
	if _, err := service.LiveHealth(context.Background(), "tenant-b", "session-a"); err == nil {
		t.Fatal("cross-tenant health read")
	}
	// The provider no longer lists the Live under the page: no health is read.
	api.fakeFacebookLifecycleAPI.pageID = "other-page"
	calls := api.healthCalls
	if _, err := service.LiveHealth(context.Background(), "tenant-a", "session-a"); err == nil || api.healthCalls != calls {
		t.Fatalf("err=%v healthCalls=%d", err, api.healthCalls)
	}
}
