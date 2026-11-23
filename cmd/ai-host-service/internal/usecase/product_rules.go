package usecase

import (
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
	"github.com/livento/livento/pkg/claimsafety"
)

// A contradicting return/warranty pair no longer blocks a save: the Runtime planner leaves such claims out
// of the script (unsafe_claims). The shared claimsafety rules apply here and on product intake commit.

// checkClaimRules refuses a claim the AI may never say: a phone number or link, profanity, a 100% product discount.
func checkClaimRules(text string) error {
	if msg := claimsafety.Refusal(text); msg != "" {
		return &domain.ClaimTextError{Message: msg}
	}
	return nil
}

// checkClaimRisk asks the owner to confirm risky wording identified by the server.
func checkClaimRisk(text string, confirmedRisk bool) error {
	if confirmedRisk {
		return nil
	}
	if phrases := claimsafety.RiskyPhrases(text); len(phrases) > 0 {
		return &domain.ClaimRiskError{Phrases: phrases}
	}
	return nil
}
