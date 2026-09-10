package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type broadcastDestinationRepoStub struct {
	created      domain.BroadcastDestination
	plaintextURL string
}

func (r *broadcastDestinationRepoStub) CreateBroadcastDestination(
	_ context.Context,
	destination domain.BroadcastDestination,
	plaintextURL string,
) (*domain.BroadcastDestination, error) {
	r.created = destination
	r.plaintextURL = plaintextURL
	return &destination, nil
}

func (r *broadcastDestinationRepoStub) ListBroadcastDestinations(context.Context, string, string) ([]domain.BroadcastDestination, error) {
	return nil, nil
}

func (r *broadcastDestinationRepoStub) DisableBroadcastDestination(context.Context, string, string) error {
	return nil
}

func (r *broadcastDestinationRepoStub) ResolveBroadcastDestinations(context.Context, string, []string) ([]domain.ResolvedBroadcastDestination, error) {
	return nil, nil
}

func TestBroadcastDestinationCreateRedactsSecret(t *testing.T) {
	repository := &broadcastDestinationRepoStub{}
	service := NewBroadcastDestinationService(repository, BroadcastDestinationOptions{
		AllowedHostSuffixes: []string{"youtube.com"},
		StrictHostAllowlist: true,
	})

	item, err := service.Create(context.Background(), "tenant-1", "owner-1", domain.CreateBroadcastDestinationRequest{
		Platform:  "youtube",
		Name:      "Kênh chính",
		StreamURL: "rtmps://a.rtmp.youtube.com/live2",
		StreamKey: "super-secret-key",
	})
	if err != nil {
		t.Fatalf("Create returned error: %v", err)
	}
	if repository.plaintextURL != "rtmps://a.rtmp.youtube.com/live2/super-secret-key" {
		t.Fatalf("plaintext passed to encryption repository = %q", repository.plaintextURL)
	}
	if strings.Contains(item.RedactedURL, "super-secret-key") || item.RedactedURL != "rtmps://a.rtmp.youtube.com/…" {
		t.Fatalf("redacted_url = %q", item.RedactedURL)
	}
}

func TestBroadcastDestinationRejectsPrivateOrUnapprovedHost(t *testing.T) {
	service := NewBroadcastDestinationService(&broadcastDestinationRepoStub{}, BroadcastDestinationOptions{
		AllowedHostSuffixes: []string{"youtube.com"},
		StrictHostAllowlist: true,
	})

	for _, rawURL := range []string{
		"rtmp://127.0.0.1/live/key",
		"rtmps://evil.example/live/key",
		"https://a.rtmp.youtube.com/live/key",
	} {
		_, err := service.Create(context.Background(), "tenant-1", "owner-1", domain.CreateBroadcastDestinationRequest{
			Platform: "youtube",
			Name:     "blocked",
			RTMPURL:  rawURL,
		})
		if !errors.Is(err, domain.ErrBroadcastDestinationHostDenied) && !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("Create(%q) error = %v, want validation/host denial", rawURL, err)
		}
	}
}
