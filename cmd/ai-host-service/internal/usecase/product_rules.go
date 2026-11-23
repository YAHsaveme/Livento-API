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

// checkClaim is checkClaimRules plus the owner's confirmation of a risky (health or absolute) wording. The risk is
// computed here; the client only says that the owner confirmed.
func checkClaim(text string, confirmedRisk bool) error {
	if err := checkClaimRules(text); err != nil {
		return err
	}
	if phrases := claimsafety.RiskyPhrases(text); len(phrases) > 0 && !confirmedRisk {
		return &domain.ClaimRiskError{Phrases: phrases}
	}
	return nil
}
