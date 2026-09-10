package usecase

import (
	"strings"
	"testing"
	"time"
)

func TestOAuthStateSignerIssueAndVerify(t *testing.T) {
	clock := fixedClock{}
	signer := newOAuthStateSigner(strings.Repeat("a", 32), time.Minute, clock)

	state, expiresAt, err := signer.issue("tenant-1", "actor-1", "https://example.com/callback", []string{"user.info.basic"}, "nonce-1")
	if err != nil {
		t.Fatalf("issue() error = %v", err)
	}
	if state == "" || expiresAt.IsZero() {
		t.Fatal("expected non-empty state and expiry")
	}

	payload, err := signer.verify(state, "tenant-1", "actor-1", "https://example.com/callback")
	if err != nil {
		t.Fatalf("verify() error = %v", err)
	}
	if payload.Nonce != "nonce-1" || payload.TenantID != "tenant-1" {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestOAuthStateSignerRejectsRedirectMismatch(t *testing.T) {
	signer := newOAuthStateSigner(strings.Repeat("a", 32), time.Minute, fixedClock{})
	state, _, err := signer.issue("tenant-1", "actor-1", "https://example.com/callback", nil, "nonce-1")
	if err != nil {
		t.Fatalf("issue() error = %v", err)
	}

	if _, err := signer.verify(state, "tenant-1", "actor-1", "https://evil.example.com/callback"); err == nil {
		t.Fatal("verify() error = nil, want redirect mismatch")
	}
}
