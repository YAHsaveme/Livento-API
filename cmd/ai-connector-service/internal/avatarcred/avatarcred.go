// Package avatarcred protects a workspace's own avatar-provider API key (BYOK avatar).
//
// Two independent uses of AES-256-GCM, never mixed:
//   - Vault: encryption at rest. Key AVATAR_CRED_MASTER_KEY, AAD = tenant_id|connection_id|provider.
//   - Transit: the sealed envelope sent to the Runtime over plain HTTP (S1 -> S2). Key AVATAR_CRED_TRANSIT_KEY,
//     AAD = session_id|tenant_id|provider|exp, valid for 120 seconds.
//
// Nothing here logs, formats or returns a secret in an error.
package avatarcred

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
)

const (
	EnvelopeVersion = 1
	EnvelopeAlg     = "A256GCM"
	// TransitTTL is how long a sealed envelope is valid; the Runtime allows 30 s of clock skew on top.
	TransitTTL = 120 * time.Second
	keyBytes   = 32
	nonceBytes = 12
)

var (
	ErrBadKey      = errors.New("avatarcred: key must be base64 of exactly 32 bytes")
	ErrUnknownKey  = errors.New("avatarcred: unknown key id")
	ErrDecrypt     = errors.New("avatarcred: cannot decrypt")
	ErrBadEnvelope = errors.New("avatarcred: invalid envelope")
	ErrExpired     = errors.New("avatarcred: envelope expired")
)

// Key is one 32-byte AES key and its id (stored next to the ciphertext, so a key can be rotated).
type Key struct {
	ID    string
	Bytes []byte
}

// ParseKey reads a standard-base64 32-byte key. The error never contains the input.
func ParseKey(id, b64 string) (Key, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) != keyBytes || id == "" || len(id) > 32 {
		return Key{}, ErrBadKey
	}
	return Key{ID: id, Bytes: raw}, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != keyBytes {
		return nil, ErrBadKey
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrBadKey
	}
	return cipher.NewGCM(block)
}

func seal(key, nonce, plaintext, aad []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, ErrBadEnvelope
	}
	return gcm.Seal(nil, nonce, plaintext, aad), nil
}

func open(key, nonce, ct, aad []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, ErrBadEnvelope
	}
	out, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return out, nil
}

// Hint is the only part of a secret that may be shown again: its last 4 characters, and only for a key long enough
// (16+) that 4 characters are not a large share of it. Shorter keys get an empty hint.
func Hint(secret string) string {
	if len(secret) < 16 {
		return ""
	}
	return secret[len(secret)-4:]
}

// ---- at rest ----

// Vault encrypts and decrypts stored connection secrets. ponytail: one previous key for decrypt-only rotation.
type Vault struct {
	primary  Key
	previous *Key
	rand     io.Reader
}

func NewVault(primary Key, previous *Key) (*Vault, error) {
	if len(primary.Bytes) != keyBytes || primary.ID == "" {
		return nil, ErrBadKey
	}
	if previous != nil && (len(previous.Bytes) != keyBytes || previous.ID == "" || previous.ID == primary.ID) {
		return nil, ErrBadKey
	}
	return &Vault{primary: primary, previous: previous, rand: rand.Reader}, nil
}

func restAAD(tenantID, connectionID, provider string) []byte {
	return []byte(tenantID + "|" + connectionID + "|" + provider)
}

// Encrypt returns nonce||ciphertext||tag and the id of the key used.
func (v *Vault) Encrypt(tenantID, connectionID, provider, secret string) ([]byte, string, error) {
	nonce := make([]byte, nonceBytes)
	if _, err := io.ReadFull(v.rand, nonce); err != nil {
		return nil, "", err
	}
	ct, err := seal(v.primary.Bytes, nonce, []byte(secret), restAAD(tenantID, connectionID, provider))
	if err != nil {
		return nil, "", err
	}
	return append(nonce, ct...), v.primary.ID, nil
}

func (v *Vault) Decrypt(tenantID, connectionID, provider, keyID string, blob []byte) (string, error) {
	var key []byte
	switch {
	case keyID == v.primary.ID:
		key = v.primary.Bytes
	case v.previous != nil && keyID == v.previous.ID:
		key = v.previous.Bytes
	default:
		return "", ErrUnknownKey
	}
	if len(blob) <= nonceBytes {
		return "", ErrDecrypt
	}
	out, err := open(key, blob[:nonceBytes], blob[nonceBytes:], restAAD(tenantID, connectionID, provider))
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ---- transit ----

// Envelope is the JSON object sent to the Runtime as avatar_credential_envelope.
type Envelope struct {
	V     int    `json:"v"`
	Alg   string `json:"alg"`
	KID   string `json:"kid"`
	Nonce string `json:"nonce"`
	CT    string `json:"ct"`
	Exp   int64  `json:"exp"`
}

// Transit seals a key for one Runtime session (or one check).
type Transit struct {
	key  Key
	now  func() time.Time
	rand io.Reader
}

func NewTransit(key Key) (*Transit, error) {
	if len(key.Bytes) != keyBytes || key.ID == "" {
		return nil, ErrBadKey
	}
	return &Transit{key: key, now: time.Now, rand: rand.Reader}, nil
}

// TransitAAD is session_id|tenant_id|provider|exp (ASCII, exp in decimal seconds).
func TransitAAD(sessionID, tenantID, provider string, exp int64) []byte {
	return []byte(sessionID + "|" + tenantID + "|" + provider + "|" + strconv.FormatInt(exp, 10))
}

type transitPlain struct {
	APIKey   string `json:"api_key"`
	Provider string `json:"provider"`
}

func (t *Transit) Seal(sessionID, tenantID, provider, apiKey string) (*Envelope, error) {
	nonce := make([]byte, nonceBytes)
	if _, err := io.ReadFull(t.rand, nonce); err != nil {
		return nil, err
	}
	return t.sealWith(nonce, t.now().Add(TransitTTL).Unix(), sessionID, tenantID, provider, apiKey)
}

func (t *Transit) sealWith(nonce []byte, exp int64, sessionID, tenantID, provider, apiKey string) (*Envelope, error) {
	plain, err := json.Marshal(transitPlain{APIKey: apiKey, Provider: provider})
	if err != nil {
		return nil, err
	}
	ct, err := seal(t.key.Bytes, nonce, plain, TransitAAD(sessionID, tenantID, provider, exp))
	if err != nil {
		return nil, err
	}
	return &Envelope{
		V: EnvelopeVersion, Alg: EnvelopeAlg, KID: t.key.ID,
		Nonce: base64.StdEncoding.EncodeToString(nonce), CT: base64.StdEncoding.EncodeToString(ct), Exp: exp,
	}, nil
}

// Open is what the Runtime does (Python there). It exists here for the interop vector and tamper tests.
func (t *Transit) Open(env *Envelope, sessionID, tenantID, provider string) (string, error) {
	if env == nil || env.V != EnvelopeVersion || env.Alg != EnvelopeAlg {
		return "", ErrBadEnvelope
	}
	if env.KID != t.key.ID {
		return "", ErrUnknownKey
	}
	if now := t.now().Unix(); env.Exp < now || env.Exp > now+int64(TransitTTL/time.Second)+30 {
		return "", ErrExpired
	}
	nonce, err1 := base64.StdEncoding.DecodeString(env.Nonce)
	ct, err2 := base64.StdEncoding.DecodeString(env.CT)
	if err1 != nil || err2 != nil {
		return "", ErrBadEnvelope
	}
	plain, err := open(t.key.Bytes, nonce, ct, TransitAAD(sessionID, tenantID, provider, env.Exp))
	if err != nil {
		return "", err
	}
	var p transitPlain
	if err := json.Unmarshal(plain, &p); err != nil || p.Provider != provider {
		return "", fmt.Errorf("%w: plaintext", ErrBadEnvelope)
	}
	return p.APIKey, nil
}
