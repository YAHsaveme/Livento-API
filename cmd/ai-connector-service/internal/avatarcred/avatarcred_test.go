package avatarcred

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	tTenant = "22222222-2222-4222-8222-222222222222"
	tConn   = "44444444-4444-4444-8444-444444444444"
	tSess   = "33333333-3333-4333-8333-333333333333"
)

func testKey(t *testing.T, id string, fill byte) Key {
	t.Helper()
	k, err := ParseKey(id, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestParseKeyRejectsBadInputWithoutEcho(t *testing.T) {
	for _, in := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := ParseKey("k1", in); !errors.Is(err, ErrBadKey) || strings.Contains(err.Error(), in) && in != "" {
			t.Fatalf("%q: %v", in, err)
		}
	}
	if _, err := ParseKey("", base64.StdEncoding.EncodeToString(make([]byte, 32))); err == nil {
		t.Fatal("empty key id accepted")
	}
}

func TestVaultRoundTripAADAndRotation(t *testing.T) {
	v, err := NewVault(testKey(t, "k2", 2), nil)
	if err != nil {
		t.Fatal(err)
	}
	blob, kid, err := v.Encrypt(tTenant, tConn, "simli", "key_live_secret_value")
	if err != nil || kid != "k2" || bytes.Contains(blob, []byte("secret_value")) {
		t.Fatalf("encrypt: %v kid=%s", err, kid)
	}
	got, err := v.Decrypt(tTenant, tConn, "simli", kid, blob)
	if err != nil || got != "key_live_secret_value" {
		t.Fatalf("decrypt: %q %v", got, err)
	}
	// AAD binds tenant, connection and provider: copying the row elsewhere must fail.
	for _, c := range [][3]string{{"other", tConn, "simli"}, {tTenant, "other", "simli"}, {tTenant, tConn, "lemonslice"}} {
		if _, err := v.Decrypt(c[0], c[1], c[2], kid, blob); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("AAD %v not enforced: %v", c, err)
		}
	}
	tampered := append([]byte(nil), blob...)
	tampered[len(tampered)-1] ^= 1
	if _, err := v.Decrypt(tTenant, tConn, "simli", kid, tampered); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("tamper: %v", err)
	}
	if _, err := v.Decrypt(tTenant, tConn, "simli", "k9", blob); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("unknown key id: %v", err)
	}
	if _, err := v.Decrypt(tTenant, tConn, "simli", kid, blob[:5]); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("short blob: %v", err)
	}
	// Rotation: a new primary still reads rows sealed by the previous key.
	prev := testKey(t, "k2", 2)
	rotated, err := NewVault(testKey(t, "k3", 3), &prev)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := rotated.Decrypt(tTenant, tConn, "simli", "k2", blob); err != nil || got != "key_live_secret_value" {
		t.Fatalf("rotated read: %q %v", got, err)
	}
	if _, kid2, _ := rotated.Encrypt(tTenant, tConn, "simli", "x"); kid2 != "k3" {
		t.Fatalf("new rows must use the new key, got %s", kid2)
	}
	if _, err := NewVault(testKey(t, "k2", 2), &prev); err == nil {
		t.Fatal("previous key with the same id must be refused")
	}
}

func TestTransitRoundTripAndRejections(t *testing.T) {
	now := time.Unix(1893456000, 0)
	tr, err := NewTransit(testKey(t, "t1", 7))
	if err != nil {
		t.Fatal(err)
	}
	tr.now = func() time.Time { return now }
	env, err := tr.Seal(tSess, tTenant, "lemonslice", "key_tenant_key_123")
	if err != nil {
		t.Fatal(err)
	}
	if env.Exp != now.Add(120*time.Second).Unix() || env.V != 1 || env.Alg != "A256GCM" || env.KID != "t1" {
		t.Fatalf("envelope header: %+v", env)
	}
	raw, _ := json.Marshal(env)
	if strings.Contains(string(raw), "key_tenant_key_123") {
		t.Fatal("plaintext key visible in the envelope")
	}
	if got, err := tr.Open(env, tSess, tTenant, "lemonslice"); err != nil || got != "key_tenant_key_123" {
		t.Fatalf("open: %q %v", got, err)
	}
	// Wrong AAD parts.
	for _, c := range [][3]string{{"other", tTenant, "lemonslice"}, {tSess, "other", "lemonslice"}, {tSess, tTenant, "simli"}} {
		if _, err := tr.Open(env, c[0], c[1], c[2]); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("AAD %v: %v", c, err)
		}
	}
	// exp is part of the AAD: bumping it fails the tag even inside the allowed window.
	bumped := *env
	bumped.Exp++
	if _, err := tr.Open(&bumped, tSess, tTenant, "lemonslice"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("exp tamper: %v", err)
	}
	// Expiry.
	tr.now = func() time.Time { return now.Add(121 * time.Second) }
	if _, err := tr.Open(env, tSess, tTenant, "lemonslice"); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
	// Too far in the future (exp must be <= now+150).
	tr.now = func() time.Time { return now.Add(-60 * time.Second) }
	if _, err := tr.Open(env, tSess, tTenant, "lemonslice"); !errors.Is(err, ErrExpired) {
		t.Fatalf("far future: %v", err)
	}
	tr.now = func() time.Time { return now }
	// Key id mismatch, bit flip, bad base64.
	badKid := *env
	badKid.KID = "t2"
	if _, err := tr.Open(&badKid, tSess, tTenant, "lemonslice"); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("kid: %v", err)
	}
	ct, _ := base64.StdEncoding.DecodeString(env.CT)
	ct[0] ^= 1
	flipped := *env
	flipped.CT = base64.StdEncoding.EncodeToString(ct)
	if _, err := tr.Open(&flipped, tSess, tTenant, "lemonslice"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("flip: %v", err)
	}
	junk := *env
	junk.Nonce = "***"
	if _, err := tr.Open(&junk, tSess, tTenant, "lemonslice"); !errors.Is(err, ErrBadEnvelope) {
		t.Fatalf("base64: %v", err)
	}
	// A different transit key cannot open it.
	other, _ := NewTransit(testKey(t, "t1", 8))
	other.now = tr.now
	if _, err := other.Open(env, tSess, tTenant, "lemonslice"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("other key: %v", err)
	}
	// Two seals of the same input use different nonces.
	env2, _ := tr.Seal(tSess, tTenant, "lemonslice", "key_tenant_key_123")
	if env2.Nonce == env.Nonce || env2.CT == env.CT {
		t.Fatal("nonce reuse")
	}
}

type vector struct {
	KeyB64    string `json:"key_b64"`
	KID       string `json:"kid"`
	NonceB64  string `json:"nonce_b64"`
	SessionID string `json:"session_id"`
	TenantID  string `json:"tenant_id"`
	Provider  string `json:"provider"`
	Exp       int64  `json:"exp"`
	AAD       string `json:"aad"`
	Plaintext string `json:"plaintext"`
	CTB64     string `json:"ct_b64"`
}

// The same file content is in the contract (BYOK_AVATAR_CONTRACT) and in the Runtime tests: Go and Python must agree byte for byte.
func TestInteropVectorMatchesPythonOutput(t *testing.T) {
	raw, err := os.ReadFile("testdata/transit_vector.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	key, err := ParseKey(v.KID, v.KeyB64)
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := NewTransit(key)
	nonce, _ := base64.StdEncoding.DecodeString(v.NonceB64)
	if got := string(TransitAAD(v.SessionID, v.TenantID, v.Provider, v.Exp)); got != v.AAD {
		t.Fatalf("aad %q != %q", got, v.AAD)
	}
	env, err := tr.sealWith(nonce, v.Exp, v.SessionID, v.TenantID, v.Provider, "key_test_0123456789")
	if err != nil {
		t.Fatal(err)
	}
	if env.CT != v.CTB64 {
		t.Fatalf("ciphertext differs from the Python-generated vector:\n got %s\nwant %s", env.CT, v.CTB64)
	}
	// And the vector's plaintext is exactly what we marshal.
	plain, _ := json.Marshal(transitPlain{APIKey: "key_test_0123456789", Provider: v.Provider})
	if string(plain) != v.Plaintext {
		t.Fatalf("plaintext bytes %q != %q", plain, v.Plaintext)
	}
	tr.now = func() time.Time { return time.Unix(v.Exp-10, 0) }
	if got, err := tr.Open(env, v.SessionID, v.TenantID, v.Provider); err != nil || got != "key_test_0123456789" {
		t.Fatalf("open vector: %q %v", got, err)
	}
}

func TestHintIsLastFourOnly(t *testing.T) {
	if Hint("key_live_abcd1234") != "1234" || Hint("abc") != "" || Hint("short-key-12345") != "" || Hint("0123456789abcdef") != "cdef" {
		t.Fatal("hint")
	}
}
