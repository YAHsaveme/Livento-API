package usecase

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/facebookapi"
)

// P0-FB-010 hardening and media-join support for the Facebook Live lifecycle.
// The stream URL never leaves this service: nothing below returns it.

// DefaultFacebookIngestHostSuffixes is the strict default; deployments narrow
// or extend it with FACEBOOK_LIVE_INGEST_HOST_SUFFIXES.
var DefaultFacebookIngestHostSuffixes = []string{"facebook.com"}

// DefaultAIDisclosureText is the server-owned AI-generated identification
// appended to a created Live's description (H4 default; wording is Anh's).
const DefaultAIDisclosureText = "Nội dung phát trực tiếp này có người dẫn do AI tạo ra (AI-generated)."

// ValidateFacebookIngestURL accepts only rtmps with a plain DNS host under an
// allowed suffix: no rtmp, IP, localhost, userinfo or fragment.
func ValidateFacebookIngestURL(raw string, allowedSuffixes []string) error {
	parsed, err := validateBroadcastURL(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	if parsed.Scheme != "rtmps" {
		return fmt.Errorf("%w: Facebook ingest must be rtmps", domain.ErrValidation)
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	for _, suffix := range allowedSuffixes {
		suffix = strings.ToLower(strings.TrimSpace(suffix))
		if suffix != "" && net.ParseIP(suffix) == nil && (host == suffix || strings.HasSuffix(host, "."+suffix)) {
			return nil
		}
	}
	return domain.ErrBroadcastDestinationHostDenied
}

// WithIngestPolicy sets the ingest host allowlist and the AI disclosure text.
// Empty values keep the defaults.
func (s *FacebookLiveLifecycle) WithIngestPolicy(hostSuffixes []string, disclosure string) *FacebookLiveLifecycle {
	if suffixes := normalizeHostSuffixes(hostSuffixes); len(suffixes) > 0 {
		s.ingestSuffixes = suffixes
	}
	if strings.TrimSpace(disclosure) != "" {
		s.aiDisclosure = strings.TrimSpace(disclosure)
	}
	return s
}

func (s *FacebookLiveLifecycle) ingestHostSuffixes() []string {
	if len(s.ingestSuffixes) == 0 {
		return DefaultFacebookIngestHostSuffixes
	}
	return s.ingestSuffixes
}

// withAIDisclosure appends the identification once.
func (s *FacebookLiveLifecycle) withAIDisclosure(description string) string {
	text := s.aiDisclosure
	if text == "" {
		text = DefaultAIDisclosureText
	}
	description = strings.TrimSpace(description)
	if strings.Contains(description, text) {
		return description
	}
	if description == "" {
		return text
	}
	return description + "\n\n" + text
}

// FacebookLiveHealthAPI is optional: only the real Graph client has it.
type FacebookLiveHealthAPI interface {
	GetLiveVideoHealth(context.Context, string, string) (*facebookapi.LiveVideoHealth, error)
}

// LiveHealth reads ingest health for this session's own bound Live. The page
// ownership check runs first; no stream URL is read or returned.
func (s *FacebookLiveLifecycle) LiveHealth(ctx context.Context, tenantID, sessionID string) (*facebookapi.LiveVideoHealth, error) {
	binding, _, err := s.loadAuthorized(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	switch binding.State {
	case domain.FacebookLiveBindingStateBound, domain.FacebookLiveBindingStatePublished:
	case domain.FacebookLiveBindingStateReconciliationRequired:
		return nil, domain.ErrFacebookLiveReconciliationRequired
	case domain.FacebookLiveBindingStateCreating:
		return nil, domain.ErrFacebookLiveBindingInProgress
	default:
		return nil, domain.ErrFacebookLiveProviderStateIncompatible
	}
	healthAPI, ok := s.api.(FacebookLiveHealthAPI)
	if !ok {
		return nil, errors.New("facebook live health is not supported by this client")
	}
	connection, token, err := s.authorize(ctx, binding)
	if err != nil {
		return nil, err
	}
	if _, err := s.api.GetPageLiveVideo(ctx, token, connection.ExternalAccountID, binding.ExternalSessionID); err != nil {
		return nil, fmt.Errorf("verify Facebook live before health: %w", err)
	}
	return healthAPI.GetLiveVideoHealth(ctx, token, binding.ExternalSessionID)
}
