package credential

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	payloadVersion byte = 1
	aes256KeySize       = 32
)

var (
	ErrNotConfigured = errors.New("platform credential encryption is not configured")
	ErrUnknownKey    = errors.New("platform credential encryption key is unknown")
	ErrInvalidData   = errors.New("platform credential ciphertext is invalid")
)

// Keyring encrypts provider credentials with AES-256-GCM and supports
// decrypt-only previous keys for zero-downtime rotation.
type Keyring struct {
	primaryID string
	keys      map[string][]byte
	random    io.Reader
}

func NewKeyring(primaryID, primaryEncoded, previousEncoded string) (*Keyring, error) {
	keyring := &Keyring{keys: map[string][]byte{}, random: rand.Reader}
	primaryEncoded = strings.TrimSpace(primaryEncoded)
	if primaryEncoded == "" {
		return keyring, nil
	}
	primaryID = strings.TrimSpace(primaryID)
	if primaryID == "" {
		primaryID = "v1"
	}
	key, err := decodeKey(primaryEncoded)
	if err != nil {
		return nil, fmt.Errorf("decode primary platform credential key: %w", err)
	}
	keyring.primaryID = primaryID
	keyring.keys[primaryID] = key

	for _, item := range strings.Split(previousEncoded, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		keyID, encoded, ok := strings.Cut(item, ":")
		keyID = strings.TrimSpace(keyID)
		if !ok || keyID == "" || strings.TrimSpace(encoded) == "" {
			return nil, fmt.Errorf("previous platform credential key must use key_id:base64 format")
		}
		if keyID == primaryID {
			return nil, fmt.Errorf("previous platform credential key %q duplicates the primary key", keyID)
		}
		key, err := decodeKey(encoded)
		if err != nil {
			return nil, fmt.Errorf("decode previous platform credential key %q: %w", keyID, err)
		}
		keyring.keys[keyID] = key
	}
	return keyring, nil
}

func (k *Keyring) Configured() bool {
	return k != nil && k.primaryID != "" && len(k.keys[k.primaryID]) == aes256KeySize
}

func (k *Keyring) PrimaryID() string {
	if k == nil {
		return ""
	}
	return k.primaryID
}

func (k *Keyring) Encrypt(plaintext string, additionalData []byte) ([]byte, string, error) {
	if plaintext == "" {
		return nil, "", nil
	}
	if !k.Configured() {
		return nil, "", ErrNotConfigured
	}
	aead, err := newGCM(k.keys[k.primaryID])
	if err != nil {
		return nil, "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(k.random, nonce); err != nil {
		return nil, "", fmt.Errorf("generate credential nonce: %w", err)
	}
	payload := make([]byte, 1, 1+len(nonce)+len(plaintext)+aead.Overhead())
	payload[0] = payloadVersion
	payload = append(payload, nonce...)
	payload = aead.Seal(payload, nonce, []byte(plaintext), additionalData)
	return payload, k.primaryID, nil
}

func (k *Keyring) Decrypt(payload []byte, keyID string, additionalData []byte) (string, error) {
	if len(payload) == 0 {
		return "", nil
	}
	if k == nil {
		return "", ErrNotConfigured
	}
	key, ok := k.keys[strings.TrimSpace(keyID)]
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrUnknownKey, keyID)
	}
	if payload[0] != payloadVersion {
		return "", fmt.Errorf("%w: unsupported version %d", ErrInvalidData, payload[0])
	}
	aead, err := newGCM(key)
	if err != nil {
		return "", err
	}
	if len(payload) < 1+aead.NonceSize()+aead.Overhead() {
		return "", ErrInvalidData
	}
	nonce := payload[1 : 1+aead.NonceSize()]
	plaintext, err := aead.Open(nil, nonce, payload[1+aead.NonceSize():], additionalData)
	if err != nil {
		return "", fmt.Errorf("%w: authentication failed", ErrInvalidData)
	}
	return string(plaintext), nil
}

func decodeKey(encoded string) ([]byte, error) {
	encoded = strings.TrimSpace(encoded)
	decoders := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	var lastErr error
	for _, decoder := range decoders {
		decoded, err := decoder.DecodeString(encoded)
		if err != nil {
			lastErr = err
			continue
		}
		if len(decoded) != aes256KeySize {
			return nil, fmt.Errorf("decoded key must be exactly %d bytes", aes256KeySize)
		}
		return decoded, nil
	}
	return nil, lastErr
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create AES-GCM: %w", err)
	}
	return aead, nil
}
