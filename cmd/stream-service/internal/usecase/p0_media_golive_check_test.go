package usecase

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// 012 closure + 010 media decision: the only way a Facebook P0 session goes
// live is a verified binding AND recorded media readiness for this generation.
func TestGoLiveCheckFacebookDecision(t *testing.T) {
	cases := []struct {
		name      string
		requested string
		gated     bool
		from      domain.StreamStatus
		r         domain.RuntimeReadiness
		want      error
	}{
		{"gate off stays closed", "", false, domain.StatusReady, p0ReadinessWithMedia(true), domain.ErrMediaCapabilityRequired},
		{"client live id, gate off", "x", false, domain.StatusReady, p0ReadinessWithMedia(true), domain.ErrPlatformBindingDenied},
		{"client live id, gate on", "x", true, domain.StatusReady, p0ReadinessWithMedia(true), domain.ErrPlatformBindingDenied},
		{"gate on, media recorded", "", true, domain.StatusReady, p0ReadinessWithMedia(true), nil},
		{"gate on, no media evidence", "", true, domain.StatusReady, p0ReadinessWithMedia(false), domain.ErrMediaReadinessRequired},
		{"gate on, not READY", "", true, domain.StatusPreparing, p0ReadinessWithMedia(true), domain.ErrInvalidStatusTransition},
		{"gate on, binding ended", "", true, domain.StatusReady, func() domain.RuntimeReadiness {
			r := p0ReadinessWithMedia(true)
			r.LiveBindingState = "ended"
			return r
		}(), domain.ErrFacebookLiveBindingRequired},
		{"gate on, non-P0 facebook stays closed", "", true, domain.StatusReady, func() domain.RuntimeReadiness {
			r := p0ReadinessWithMedia(true)
			r.CatalogPreparationMode = "legacy"
			return r
		}(), domain.ErrMediaCapabilityRequired},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := goLiveCheck(c.requested, c.gated)(c.from, c.r)
			if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

// The readiness view claims media only from the same evidence GoLive requires.
func TestReadinessViewMediaReadyOnlyFromRecordedEvidence(t *testing.T) {
	for _, c := range []struct {
		name      string
		media     bool
		gate      domain.MediaGoLiveGate
		wantMedia bool
	}{
		{"evidence and gate", true, &gateDouble{}, true},
		{"no evidence", false, &gateDouble{}, false},
		{"evidence but gate off", true, nil, false},
		{"evidence but media row cleaned", true, &gateDouble{cleaned: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			uc, s := gatedUsecase(t, p0ReadinessWithMedia(c.media), c.gate)
			repo := uc.(*streamUsecase).repo.(*gatedRepo)
			repo.sessions[s.ID].Platform = domain.PlatformFacebook
			repo.sessions[s.ID].Status = domain.StatusReady
			view, err := uc.GetSessionReadiness(context.Background(), s.TenantID, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if view.MediaReady != c.wantMedia || view.ViewerReady {
				t.Fatalf("view = %+v", view)
			}
			if got := slices.Contains(view.Blockers, "media_capability_unavailable"); got == c.wantMedia {
				t.Fatalf("blockers = %v", view.Blockers)
			}
		})
	}
}
