package usecase

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

const defaultPlatformOAuthStateTTL = 10 * time.Minute

type platformOAuthStateSigner struct {
	secret []byte
	ttl    time.Duration
	clock  Clock
}

type platformOAuthStatePayload struct {
	Platform    string `json:"platform"`
	TenantID    string `json:"tenant_id"`
	ActorID     string `json:"actor_id"`
	RedirectURI string `json:"redirect_uri"`
	Nonce       string `json:"nonce"`
	ExpiresAt   int64  `json:"expires_at"`
}

func newPlatformOAuthStateSigner(secret string, ttl time.Duration, clock Clock) platformOAuthStateSigner {
	if ttl <= 0 {
		ttl = defaultPlatformOAuthStateTTL
	}
	return platformOAuthStateSigner{secret: []byte(strings.TrimSpace(secret)), ttl: ttl, clock: clock}
}

func (s platformOAuthStateSigner) issue(platform, tenantID, actorID, redirectURI string) (string, time.Time, error) {
	if len(s.secret) < 32 {
		return "", time.Time{}, fmt.Errorf("%w: PLATFORM_OAUTH_STATE_SECRET must be at least 32 bytes", domain.ErrPlatformOAuthNotConfigured)
	}
	nonce, err := randomNonce()
	if err != nil {
		return "", time.Time{}, err
	}
	expiresAt := s.clock.Now().Add(s.ttl)
	payload, err := json.Marshal(platformOAuthStatePayload{
		Platform: platform, TenantID: tenantID, ActorID: actorID, RedirectURI: redirectURI,
		Nonce: nonce, ExpiresAt: expiresAt.Unix(),
	})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("marshal platform OAuth state: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + s.sign(encoded), expiresAt, nil
}

func (s platformOAuthStateSigner) verify(raw, platform, tenantID, actorID, redirectURI string) error {
	if len(s.secret) < 32 {
		return fmt.Errorf("%w: PLATFORM_OAUTH_STATE_SECRET must be at least 32 bytes", domain.ErrPlatformOAuthNotConfigured)
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 2 || !hmac.Equal([]byte(s.sign(parts[0])), []byte(parts[1])) {
		return fmt.Errorf("%w: invalid OAuth state", domain.ErrValidation)
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return fmt.Errorf("%w: invalid OAuth state", domain.ErrValidation)
	}
	var payload platformOAuthStatePayload
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		return fmt.Errorf("%w: invalid OAuth state", domain.ErrValidation)
	}
	if payload.ExpiresAt <= s.clock.Now().Unix() || payload.Platform != platform || payload.TenantID != tenantID ||
		payload.ActorID != actorID || payload.RedirectURI != redirectURI {
		return fmt.Errorf("%w: expired or mismatched OAuth state", domain.ErrValidation)
	}
	return nil
}

func (s platformOAuthStateSigner) sign(value string) string {
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}
