package usecase

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

const defaultTikTokOAuthStateTTL = 10 * time.Minute

type oauthStateSigner struct {
	secret []byte
	ttl    time.Duration
	clock  Clock
}

type oauthStatePayload struct {
	TenantID    string   `json:"tenant_id"`
	ActorID     string   `json:"actor_id"`
	RedirectURI string   `json:"redirect_uri"`
	Scopes      []string `json:"scopes"`
	Nonce       string   `json:"nonce"`
	IssuedAt    int64    `json:"issued_at"`
	ExpiresAt   int64    `json:"expires_at"`
}

func newOAuthStateSigner(secret string, ttl time.Duration, clock Clock) oauthStateSigner {
	if ttl <= 0 {
		ttl = defaultTikTokOAuthStateTTL
	}
	return oauthStateSigner{
		secret: []byte(strings.TrimSpace(secret)),
		ttl:    ttl,
		clock:  clock,
	}
}

func (s oauthStateSigner) enabled() bool {
	return len(s.secret) >= 32
}

func (s oauthStateSigner) issue(tenantID, actorID, redirectURI string, scopes []string, nonce string) (string, time.Time, error) {
	if !s.enabled() {
		return "", time.Time{}, fmt.Errorf("%w: TIKTOK_OAUTH_STATE_SECRET must be at least 32 bytes", domain.ErrValidation)
	}
	now := s.clock.Now()
	expiresAt := now.Add(s.ttl)
	if strings.TrimSpace(nonce) == "" {
		generated, err := randomNonce()
		if err != nil {
			return "", time.Time{}, err
		}
		nonce = generated
	}
	payload := oauthStatePayload{
		TenantID:    strings.TrimSpace(tenantID),
		ActorID:     strings.TrimSpace(actorID),
		RedirectURI: strings.TrimSpace(redirectURI),
		Scopes:      append([]string(nil), scopes...),
		Nonce:       strings.TrimSpace(nonce),
		IssuedAt:    now.Unix(),
		ExpiresAt:   expiresAt.Unix(),
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("marshal OAuth state: %w", err)
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signature := s.sign(encodedPayload)
	return encodedPayload + "." + signature, expiresAt, nil
}

func (s oauthStateSigner) verify(rawState, tenantID, actorID, redirectURI string) (*oauthStatePayload, error) {
	if !s.enabled() {
		return nil, domain.ErrTikTokNotConfigured
	}
	parts := strings.Split(rawState, ".")
	if len(parts) != 2 {
		return nil, fmt.Errorf("%w: invalid OAuth state", domain.ErrValidation)
	}
	if !hmac.Equal([]byte(s.sign(parts[0])), []byte(parts[1])) {
		return nil, fmt.Errorf("%w: OAuth state signature mismatch", domain.ErrValidation)
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid OAuth state payload", domain.ErrValidation)
	}
	var payload oauthStatePayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return nil, fmt.Errorf("%w: invalid OAuth state JSON", domain.ErrValidation)
	}
	now := s.clock.Now().Unix()
	if payload.ExpiresAt <= now {
		return nil, fmt.Errorf("%w: OAuth state expired", domain.ErrValidation)
	}
	if payload.TenantID != strings.TrimSpace(tenantID) {
		return nil, fmt.Errorf("%w: OAuth state tenant mismatch", domain.ErrValidation)
	}
	if payload.ActorID != strings.TrimSpace(actorID) {
		return nil, fmt.Errorf("%w: OAuth state actor mismatch", domain.ErrValidation)
	}
	if payload.RedirectURI != strings.TrimSpace(redirectURI) {
		return nil, fmt.Errorf("%w: OAuth state redirect_uri mismatch", domain.ErrValidation)
	}
	return &payload, nil
}

func (s oauthStateSigner) sign(payload string) string {
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func randomNonce() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate OAuth nonce: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
