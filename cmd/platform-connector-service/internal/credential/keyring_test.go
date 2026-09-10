package credential

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestKeyringEncryptDecryptUsesAAD(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", 32)))
	keyring, err := NewKeyring("primary", key, "")
	if err != nil {
		t.Fatalf("NewKeyring: %v", err)
	}
	payload, keyID, err := keyring.Encrypt("provider-token", []byte("tenant|tiktok|account|access"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if keyID != "primary" {
		t.Fatalf("key id = %q", keyID)
	}
	plaintext, err := keyring.Decrypt(payload, keyID, []byte("tenant|tiktok|account|access"))
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if plaintext != "provider-token" {
		t.Fatalf("plaintext = %q", plaintext)
	}
	if _, err := keyring.Decrypt(payload, keyID, []byte("other-tenant")); !errors.Is(err, ErrInvalidData) {
		t.Fatalf("wrong AAD error = %v, want ErrInvalidData", err)
	}
}

func TestKeyringSupportsPreviousDecryptOnlyKey(t *testing.T) {
	oldKey := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("o", 32)))
	newKey := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("n", 32)))
	oldRing, err := NewKeyring("old", oldKey, "")
	if err != nil {
		t.Fatal(err)
	}
	payload, _, err := oldRing.Encrypt("refresh-token", []byte("aad"))
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := NewKeyring("new", newKey, "old:"+oldKey)
	if err != nil {
		t.Fatal(err)
	}
	plaintext, err := rotated.Decrypt(payload, "old", []byte("aad"))
	if err != nil || plaintext != "refresh-token" {
		t.Fatalf("Decrypt with old key = %q, %v", plaintext, err)
	}
}

func TestKeyringFailsClosedWithoutPrimaryKey(t *testing.T) {
	keyring, err := NewKeyring("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if keyring.Configured() {
		t.Fatal("empty keyring must not be configured")
	}
	if _, _, err := keyring.Encrypt("secret", nil); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("Encrypt error = %v, want ErrNotConfigured", err)
	}
}
