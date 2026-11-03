package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/avatarcred"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
)

// buildBYOKAvatar builds the BYOK avatar service. main calls it ONLY when LIVENTO_BYOK_AVATAR_ENABLED is on, so with the
// flag off no key is read and nothing is constructed. Flag on with a missing or malformed key (or no Runtime internal
// token) is an error: the service refuses to start rather than run half-configured. Errors never contain a secret.
func buildBYOKAvatar(repo domain.AvatarConnectionRepository, runtime any, getenv func(string) string) (*usecase.AvatarConnectionService, error) {
	vault, transit, err := avatarcred.LoadKeys(getenv)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(getenv("AI_RUNTIME_INTERNAL_TOKEN")) == "" {
		return nil, errors.New("AI_RUNTIME_INTERNAL_TOKEN is required when LIVENTO_BYOK_AVATAR_ENABLED is on")
	}
	checker, ok := runtime.(usecase.AvatarCredentialChecker)
	if !ok {
		return nil, errors.New("the AI Runtime client cannot send an avatar credential check")
	}
	providers, err := parseBYOKProviders(getenv("LIVENTO_BYOK_PROVIDERS"))
	if err != nil {
		return nil, err
	}
	plans, _ := repo.(usecase.PaidPlanChecker) // the Postgres repository; anything else = nobody is paid (fail closed)
	return usecase.NewAvatarConnectionService(repo, usecase.AvatarConnectionOptions{
		Providers: providers, Vault: vault, Transit: transit, Checker: checker, Plans: plans,
	}), nil
}

// parseBYOKProviders reads LIVENTO_BYOK_PROVIDERS (comma list, default "lemonslice"). bithuman and the wave-2 providers (beyondpresence, tavus, anam, runway) must be named explicitly.
func parseBYOKProviders(raw string) (map[string]bool, error) {
	out := map[string]bool{}
	if strings.TrimSpace(raw) == "" {
		raw = domain.AvatarProviderLemonSlice
	}
	for _, name := range strings.Split(raw, ",") {
		name = strings.ToLower(strings.TrimSpace(name))
		switch name {
		case "":
		case domain.AvatarProviderLemonSlice, domain.AvatarProviderSimli, domain.AvatarProviderBitHuman,
			domain.AvatarProviderBeyondPresence, domain.AvatarProviderTavus, domain.AvatarProviderAnam, domain.AvatarProviderRunway:
			out[name] = true
		default:
			return nil, fmt.Errorf("LIVENTO_BYOK_PROVIDERS names an unknown provider %q", name)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("LIVENTO_BYOK_PROVIDERS must name at least one provider")
	}
	return out, nil
}
