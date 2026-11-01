package usecase

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/avatarcred"
)

// AvatarCredentialSealer is what session start needs from the BYOK service: a cheap liveness pre-check (before any side
// effect) and the sealed envelope (right before the Runtime call, so its 120-second validity is not spent waiting).
type AvatarCredentialSealer interface {
	Verify(ctx context.Context, tenantID, connectionID string) error
	SealForSession(ctx context.Context, tenantID, sessionID, connectionID, provider string) (*avatarcred.Envelope, error)
}

// AvatarCredentialChecker asks the Runtime to verify a sealed key (Runtime internal API, see the BYOK contract).
type AvatarCredentialChecker interface {
	CheckAvatarCredential(ctx context.Context, req AvatarCredentialCheckRequest) (string, error)
}

type AvatarCredentialCheckRequest struct {
	Provider string
	TenantID string
	CheckID  string
	AvatarID string
	Envelope *avatarcred.Envelope
}

const avatarCheckTimeout = 15 * time.Second

// CheckAvatarCredential posts the sealed check to the Runtime. Any non-200 or unknown code is an error: the caller stores
// nothing and the Web sees AVATAR_PROVIDER_UNAVAILABLE. The returned error never carries the Runtime's body.
func (c *HTTPAIRuntimeClient) CheckAvatarCredential(ctx context.Context, req AvatarCredentialCheckRequest) (string, error) {
	if c.internalToken == "" {
		return "", errors.New("AI_RUNTIME_INTERNAL_TOKEN is required to check an avatar credential")
	}
	ctx, cancel := context.WithTimeout(ctx, avatarCheckTimeout)
	defer cancel()
	payload := map[string]any{
		"provider":                   req.Provider,
		"tenant_id":                  req.TenantID,
		"check_id":                   req.CheckID,
		"avatar_credential_envelope": req.Envelope,
	}
	if req.AvatarID != "" {
		payload["avatar_id"] = req.AvatarID
	}
	var out struct {
		Code string `json:"code"`
	}
	headers := http.Header{"X-Livento-Internal-Token": []string{c.internalToken}}
	if err := c.doJSONWithHeaders(ctx, http.MethodPost, "/internal/v1/avatar/credential-check", payload, &out, runtimeAuthViewer, "", "", headers); err != nil {
		var httpErr *AIRuntimeHTTPError
		if errors.As(err, &httpErr) {
			return "", fmt.Errorf("avatar credential check: runtime returned HTTP %d", httpErr.StatusCode)
		}
		return "", errors.New("avatar credential check: runtime unreachable")
	}
	switch out.Code {
	case "ok", "invalid_key", "not_found", "unknown", "provider_error":
		return out.Code, nil
	}
	return "", errors.New("avatar credential check: unexpected runtime answer")
}

var avatarErrorCodePattern = regexp.MustCompile(`AVATAR_(?:KEY_INVALID|OUT_OF_CREDIT|NOT_FOUND|PROVIDER_UNAVAILABLE|CONCURRENCY_LIMIT)`)

// AvatarErrorCode extracts the stable code the Runtime put in an upstream error detail ("" when none).
func AvatarErrorCode(detail string) string { return avatarErrorCodePattern.FindString(detail) }
