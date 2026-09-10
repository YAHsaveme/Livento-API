package usecase

import (
	"testing"
	"time"
)

func TestPlatformOAuthStateBindsProviderTenantActorAndRedirect(t *testing.T) {
	clock := catalogClock{now: time.Date(2026, 7, 31, 8, 0, 0, 0, time.UTC)}
	signer := newPlatformOAuthStateSigner("0123456789abcdef0123456789abcdef", 10*time.Minute, clock)
	state, expiresAt, err := signer.issue("youtube", "tenant-1", "actor-1", "https://livento.example/platforms/oauth/callback")
	if err != nil {
		t.Fatalf("issue() error = %v", err)
	}
	if !expiresAt.Equal(clock.now.Add(10 * time.Minute)) {
		t.Fatalf("expires_at = %v", expiresAt)
	}
	if err := signer.verify(state, "youtube", "tenant-1", "actor-1", "https://livento.example/platforms/oauth/callback"); err != nil {
		t.Fatalf("verify() error = %v", err)
	}
	if err := signer.verify(state, "twitch", "tenant-1", "actor-1", "https://livento.example/platforms/oauth/callback"); err == nil {
		t.Fatal("cross-provider state was accepted")
	}
}

func TestPlatformOAuthStateExpires(t *testing.T) {
	clock := &mutableOAuthClock{now: time.Date(2026, 7, 31, 8, 0, 0, 0, time.UTC)}
	signer := newPlatformOAuthStateSigner("0123456789abcdef0123456789abcdef", time.Minute, clock)
	state, _, err := signer.issue("youtube", "tenant-1", "actor-1", "https://livento.example/platforms/oauth/callback")
	if err != nil {
		t.Fatal(err)
	}
	clock.now = clock.now.Add(2 * time.Minute)
	if err := signer.verify(state, "youtube", "tenant-1", "actor-1", "https://livento.example/platforms/oauth/callback"); err == nil {
		t.Fatal("expired state was accepted")
	}
}

type mutableOAuthClock struct{ now time.Time }

func (c *mutableOAuthClock) Now() time.Time { return c.now }
