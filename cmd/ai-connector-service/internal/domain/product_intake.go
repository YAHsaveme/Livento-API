package domain

import (
	"context"
	"errors"
	"strings"
	"unicode"

	"github.com/livento/livento/pkg/claimsafety"
	"golang.org/x/text/unicode/norm"
)

// Product intake: a merchant pastes free text, the Runtime proposes facts, the merchant ticks them, and only ticked
// facts become APPROVED claims (product_claims). Stateless: nothing is stored until commit.

const (
	IntakeMaxExtractRunes   = 20000
	IntakeMaxExtractBytes   = 60000 // the Runtime's global request body cap is 64 KiB; refuse before calling it
	IntakeMaxCommitFacts    = 40
	IntakeMaxClaimsPerProd  = 40 // same ceiling the Studio form and the AI context use (maxClaimsPerProduct)
	IntakeMinClaimRunes     = 5
	IntakeMaxClaimRunes     = 500
	IntakeMaxFlagsPerFact   = 12
	IntakeMaxFlagNameLength = 40
)

// IntakeClaimTypes are the product_claims.claim_type values (migration 000015).
var IntakeClaimTypes = map[string]bool{
	"feature": true, "benefit": true, "ingredient": true, "usage": true, "promotion": true,
	"warranty": true, "shipping": true, "compliance": true, "limitation": true, "faq": true,
}

// IntakeRiskFlags need an explicit owner confirmation. They are the exact flag names of the Runtime extractor
// (product_intake/extractor.py _RISK_PATTERNS keys: health, certification, guarantee, superlative, discount, time_limited);
// "health_claim" is accepted as an alias. "unknown_proper_name" and "edited" are informational only.
// "other_product" (the fact seems to describe another product than the one being edited) is computed by the Runtime from
// the source text and the product name; the API cannot recompute it at commit (the extract result is not stored), so it
// trusts the Studio to send it back and only requires confirmed_risk when it is present.
// Independently of these flags, Commit recomputes health/absolute wording itself (claimsafety.RiskyPhrases).
var IntakeRiskFlags = map[string]bool{
	"health": true, "health_claim": true, "certification": true, "guarantee": true,
	"superlative": true, "discount": true, "time_limited": true, "other_product": true,
}

// IntakeProduct is what Extract tells the Runtime about the product being filled in (so it can drop facts about another
// product and compare prices). PriceVND is nil when the product has no price yet.
type IntakeProduct struct {
	Name     string
	PriceVND *int64
}

var (
	ErrIntakeProductNotFound = errors.New("product intake: product not found")
	ErrIntakeProductInUse    = errors.New("product intake: product is frozen by a running session")
	ErrIntakeTooManyClaims   = errors.New("product intake: too many claims on this product")
	ErrIntakeBusy            = errors.New("product intake: the product is locked by another writer, try again")
)

// IntakeCommitFact is one ticked fact. Origin says where the text came from; Flags and ConfirmedRisk are stored as evidence.
type IntakeCommitFact struct {
	Type          string   `json:"type"`
	Text          string   `json:"text"`
	Origin        string   `json:"origin"`
	Flags         []string `json:"flags"`
	ConfirmedRisk bool     `json:"confirmed_risk"`
}

type IntakeCreatedClaim struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Text string `json:"text"`
}

type IntakeCommitResult struct {
	Created           []IntakeCreatedClaim `json:"created"`
	SkippedDuplicates int                  `json:"skipped_duplicates"`
	// Warnings never block the commit, e.g. a price in a claim that differs from the product's price.
	Warnings []string `json:"warnings"`
	// PriceVND is the product's price read under the commit's row lock (0 = none); used for Warnings, not returned.
	PriceVND int64 `json:"-"`
}

type ProductIntakeRepository interface {
	// IntakeProduct is a tenant-scoped read of the product's name and price; nil when it does not exist (a product of
	// another workspace is "not found").
	IntakeProduct(ctx context.Context, tenantID, productID string) (*IntakeProduct, error)
	// CommitIntakeClaims inserts the facts as approved claims in ONE transaction under the product row lock: it refuses a
	// product frozen by a running session (ErrIntakeProductInUse), skips facts whose normalised text already exists among the
	// product's approved/draft claims or earlier in the batch, and returns ErrIntakeTooManyClaims when the product would end
	// above IntakeMaxClaimsPerProd approved+draft claims (nothing is written then).
	CommitIntakeClaims(ctx context.Context, tenantID, productID, actorID string, facts []IntakeCommitFact) (*IntakeCommitResult, error)
}

// PlanIntakeCommit decides what a commit writes: facts whose normalised text already exists among the product's approved/draft
// claims (existing) or earlier in the batch are skipped and counted; the product may not end above IntakeMaxClaimsPerProd.
func PlanIntakeCommit(existing []string, facts []IntakeCommitFact) (fresh []IntakeCommitFact, skipped int, err error) {
	seen := make(map[string]bool, len(existing)+len(facts))
	for _, text := range existing {
		seen[IntakeKey(text)] = true
	}
	for _, f := range facts {
		key := IntakeKey(f.Text)
		if seen[key] {
			skipped++
			continue
		}
		seen[key] = true
		fresh = append(fresh, f)
	}
	// Only a commit that would ADD claims can overflow: a product already over the cap (written through another path) still
	// accepts a commit whose facts are all duplicates.
	if len(fresh) > 0 && len(existing)+len(fresh) > IntakeMaxClaimsPerProd {
		return nil, 0, ErrIntakeTooManyClaims
	}
	return fresh, skipped, nil
}

// CleanClaimText prepares a claim text that will later be SPOKEN: HTML tags and emoji removed, NFC, every run of whitespace
// (newline, CR, tab, U+2028/2029, NBSP, other Unicode spaces) becomes one space, and any remaining control character (C0/C1,
// NUL included) or invalid UTF-8 rejects the text. ok is false for such text.
func CleanClaimText(raw string) (string, bool) {
	raw = norm.NFC.String(claimsafety.StripMarkup(raw))
	var b strings.Builder
	space := false
	for _, r := range raw {
		switch {
		case r == unicode.ReplacementChar:
			return "", false
		case unicode.IsSpace(r):
			space = true
		case unicode.IsControl(r):
			return "", false
		default:
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		}
	}
	return b.String(), true
}

// IntakeKey is the duplicate key of a claim text: NFC, lower case, single spaces, no trailing sentence punctuation.
func IntakeKey(text string) string {
	text = strings.ToLower(norm.NFC.String(text))
	text = strings.Join(strings.Fields(text), " ")
	return strings.TrimRightFunc(text, func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) })
}
