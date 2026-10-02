package usecase

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

func facebookReadiness() domain.RuntimeReadiness {
	r := p0Readiness(true)
	r.Platform = domain.PlatformFacebook
	r.PlatformConnectionID, r.LiveBindingConnectionID = "connection-1", "connection-1"
	r.PlatformAccountID, r.LiveBindingPageID = "page-1", "page-1"
	r.ExternalSessionID, r.LiveBindingExternalID = "live-1", "live-1"
	r.LiveBindingState, r.PlatformConnectionUsable = "bound", true
	return r
}

func TestFacebookStartBindingFences(t *testing.T) {
	cases := []struct {
		name   string
		change func(*domain.RuntimeReadiness)
		want   error
	}{
		{"bound", func(r *domain.RuntimeReadiness) {}, nil},
		{"published", func(r *domain.RuntimeReadiness) { r.LiveBindingState = "published" }, nil},
		{"missing", func(r *domain.RuntimeReadiness) { r.LiveBindingState = "" }, domain.ErrFacebookLiveBindingRequired},
		{"creating", func(r *domain.RuntimeReadiness) { r.LiveBindingState = "creating" }, domain.ErrFacebookLiveBindingRequired},
		{"failed", func(r *domain.RuntimeReadiness) { r.LiveBindingState = "failed" }, domain.ErrFacebookLiveBindingRequired},
		{"reconciliation", func(r *domain.RuntimeReadiness) { r.LiveBindingState = "reconciliation_required" }, domain.ErrFacebookLiveBindingRequired},
		{"ended", func(r *domain.RuntimeReadiness) { r.LiveBindingState = "ended" }, domain.ErrFacebookLiveBindingRequired},
		{"missing Live", func(r *domain.RuntimeReadiness) { r.LiveBindingExternalID = "" }, domain.ErrFacebookLiveBindingRequired},
		{"wrong Live", func(r *domain.RuntimeReadiness) { r.ExternalSessionID = "other" }, domain.ErrFacebookLiveBindingRequired},
		{"wrong Page", func(r *domain.RuntimeReadiness) { r.LiveBindingPageID = "other" }, domain.ErrPlatformBindingDenied},
		{"wrong connection", func(r *domain.RuntimeReadiness) { r.LiveBindingConnectionID = "other" }, domain.ErrPlatformBindingDenied},
		{"revoked or expired connection", func(r *domain.RuntimeReadiness) { r.PlatformConnectionUsable = false }, domain.ErrPlatformBindingDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, from := range []domain.StreamStatus{domain.StatusDraft, domain.StatusScheduled} {
				r := facebookReadiness()
				tc.change(&r)
				repo := &gatedRepo{memoryRepo: newMemoryRepo(), readiness: r}
				publisher := &recordingPublisher{}
				uc := NewStreamUsecase(repo, publisher, nil, Options{Clock: fixedClock{now: time.Now()}})
				session := &domain.StreamSession{ID: "s", TenantID: "t", Status: from, Platform: domain.PlatformFacebook,
					AIHostID: "h", AIHostConfigID: "c", PlatformConnectionID: r.PlatformConnectionID, PlatformAccountID: r.PlatformAccountID, ExternalSessionID: r.ExternalSessionID}
				repo.sessions[session.ID] = session
				updated, err := uc.StartSession(context.Background(), "t", "s", "owner", domain.TransitionRequest{Metadata: map[string]any{"media_ready": true}})
				if !errors.Is(err, tc.want) {
					t.Fatalf("start error = %v, want %v", err, tc.want)
				}
				if tc.want == nil {
					if updated.Status != domain.StatusPreparing || len(publisher.events) != 1 || publisher.events[0].EventType != domain.EventSessionPrepareRequested {
						t.Fatalf("unexpected result: %+v events=%+v", updated, publisher.events)
					}
					if _, err := uc.StartSession(context.Background(), "t", "s", "owner", domain.TransitionRequest{}); !errors.Is(err, domain.ErrInvalidStatusTransition) {
						t.Fatalf("duplicate start = %v", err)
					}
				} else if repo.sessions["s"].Status != from || len(publisher.events) != 0 {
					t.Fatal("rejected start mutated state")
				}
			}
		})
	}
}

func TestFacebookGoLiveCannotReplaceBindingOrClaimMedia(t *testing.T) {
	for _, mode := range []string{"legacy", "merchant_preparation_required"} {
		for _, externalID := range []string{"", "injected-live", "live-1"} {
			r := facebookReadiness()
			r.CatalogPreparationMode = mode
			repo, uc, session := newGatedUsecase(t, r)
			repo.sessions[session.ID].ExternalSessionID = "live-1"
			repo.sessions[session.ID].Status = domain.StatusReady
			_, err := uc.GoLive(context.Background(), session.TenantID, session.ID, "owner", domain.TransitionRequest{ExternalSessionID: externalID})
			want := domain.ErrMediaCapabilityRequired
			if externalID != "" {
				want = domain.ErrPlatformBindingDenied
			}
			if !errors.Is(err, want) {
				t.Fatalf("mode=%s ID=%s: %v", mode, externalID, err)
			}
			if repo.sessions[session.ID].ExternalSessionID != "live-1" || repo.sessions[session.ID].Status != domain.StatusReady {
				t.Fatal("go-live mutated the session")
			}
		}
	}
}

func TestFacebookReadyRequiresBindingAndGeneration(t *testing.T) {
	r := facebookReadiness()
	if _, err := readyCheck(domain.RuntimeCallback{})(domain.StatusPreparing, r); err != nil {
		t.Fatal(err)
	}
	r.LiveBindingState = "ended"
	if _, err := readyCheck(domain.RuntimeCallback{})(domain.StatusPreparing, r); !errors.Is(err, domain.ErrFacebookLiveBindingRequired) {
		t.Fatal(err)
	}
	r = facebookReadiness()
	r.RuntimeMetadata = map[string]any{"media_ready": true, "merchant_binding_verified": true}
	if _, err := readyCheck(domain.RuntimeCallback{})(domain.StatusPreparing, r); !errors.Is(err, domain.ErrReadinessEvidenceRequired) {
		t.Fatal(err)
	}
}

func TestReadinessViewUsesCurrentEvidenceAndNeverClaimsMedia(t *testing.T) {
	for _, mode := range []string{"legacy", "merchant_preparation_required"} {
		for _, state := range []string{"bound", "ended"} {
			r := facebookReadiness()
			r.CatalogPreparationMode = mode
			r.LiveBindingState = state
			repo, uc, session := newGatedUsecase(t, r)
			repo.sessions[session.ID].Platform = domain.PlatformFacebook
			repo.sessions[session.ID].Status = domain.StatusReady
			view, err := uc.GetSessionReadiness(context.Background(), session.TenantID, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if view.DependencyReady != (state == "bound") || view.MediaReady || view.ViewerReady || !slices.Contains(view.Blockers, "media_capability_unavailable") {
				t.Fatalf("view=%+v", view)
			}
		}
	}
}

func TestTikTokPlaceholderCannotStart(t *testing.T) {
	r := newMemoryRepo()
	uc := NewStreamUsecase(r, &recordingPublisher{}, nil, Options{})
	session := mustCreateSession(t, uc, time.Now())
	r.sessions[session.ID].PlatformAccountID = "pending-connection"
	if _, err := uc.StartSession(context.Background(), session.TenantID, session.ID, "owner", domain.TransitionRequest{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatal(err)
	}
}

func TestTikTokGoLiveStillRecordsExternalSessionID(t *testing.T) {
	for name, readiness := range map[string]domain.RuntimeReadiness{
		"legacy": {CatalogPreparationMode: "legacy"},
		"P0":     p0Readiness(true),
	} {
		repo, uc, session := newGatedUsecase(t, readiness)
		repo.sessions[session.ID].Status = domain.StatusReady
		live, err := uc.GoLive(context.Background(), session.TenantID, session.ID, "connector", domain.TransitionRequest{ExternalSessionID: "tt-live-1"})
		if err != nil || live.Status != domain.StatusLive || live.ExternalSessionID != "tt-live-1" {
			t.Fatalf("%s: go-live = %+v %v", name, live, err)
		}
	}
}

func TestReadinessViewShapes(t *testing.T) {
	noBinding := facebookReadiness()
	noBinding.LiveBindingState, noBinding.LiveBindingExternalID = "", ""
	revoked := facebookReadiness()
	revoked.PlatformConnectionUsable = false
	for _, tc := range []struct {
		name      string
		platform  string
		status    domain.StreamStatus
		readiness domain.RuntimeReadiness
		ready     bool
		bound     bool
		blockers  []string
	}{
		{"legacy ready", domain.PlatformTikTok, domain.StatusReady, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, true, false, []string{"media_capability_unavailable"}},
		{"legacy preparing", domain.PlatformTikTok, domain.StatusPreparing, domain.RuntimeReadiness{CatalogPreparationMode: "legacy"}, false, false, []string{"session_not_ready", "media_capability_unavailable"}},
		{"P0 unbound", domain.PlatformTikTok, domain.StatusPreparing, p0Readiness(false), false, false, []string{"merchant_binding_required", "session_not_ready", "media_capability_unavailable"}},
		{"P0 bound", domain.PlatformTikTok, domain.StatusReady, p0Readiness(true), true, false, []string{"media_capability_unavailable"}},
		{"Facebook bound preparing", domain.PlatformFacebook, domain.StatusPreparing, facebookReadiness(), false, true, []string{"session_not_ready", "media_capability_unavailable"}},
		{"Facebook no binding", domain.PlatformFacebook, domain.StatusScheduled, noBinding, false, false, []string{"facebook_live_binding_required", "session_not_ready", "media_capability_unavailable"}},
		{"Facebook revoked", domain.PlatformFacebook, domain.StatusReady, revoked, false, false, []string{"platform_binding_forbidden", "media_capability_unavailable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, uc, session := newGatedUsecase(t, tc.readiness)
			repo.sessions[session.ID].Platform, repo.sessions[session.ID].Status = tc.platform, tc.status
			view, err := uc.GetSessionReadiness(context.Background(), session.TenantID, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			if view.SessionID != session.ID || view.Status != tc.status || view.DependencyReady != tc.ready || view.Platform.LiveBound != tc.bound ||
				view.MediaReady || view.ViewerReady || view.EvidenceSource != "server_verified" || !slices.Equal(view.Blockers, tc.blockers) {
				t.Fatalf("view = %+v", view)
			}
		})
	}
}
