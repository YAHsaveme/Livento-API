package usecase

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// Statements that contradict each other ("Mua rồi miễn đổi trả" vs "Có đổi trả được không? Được 100%") are
// both must-keep for the script writer, which then merged them into a promise the owner never made. They are
// refused at save time, with both lines named. The Runtime planner applies the same rule as a safety net
// (ai-livestream-commerce-vn unsafe_claims): change both together. Matched on accent-folded text.
var (
	policyKinds = map[string]*regexp.Regexp{
		"return":   regexp.MustCompile(`\bdoi tra\b|\bdoi hang\b|\btra hang\b|\btra lai\b|\bhoan tien\b|\bhoan lai\b`),
		"warranty": regexp.MustCompile(`\bbao hanh\b`),
	}
	policyNo  = regexp.MustCompile(`\bmien (?:doi|tra)\b|\bkhong (?:duoc |ho tro |cho |chap nhan )?(?:doi|tra|hoan|bao hanh)\b`)
	policyYes = regexp.MustCompile(`\b(?:duoc|co|ho tro|cho phep|mien phi) (?:doi|tra|hoan|bao hanh)\b|\b(?:doi|tra|hoan)\b[^.?]*?\b(?:duoc|mien phi)\b|\bbao hanh \d`)
	answerYes = regexp.MustCompile(`^\W*(?:duoc|co|vang|da|dung)\b`)
	answerNo  = regexp.MustCompile(`^\W*(?:khong|chua)\b`)
	// A denial with a scope ("không bảo hành khi rơi vỡ", "không đổi trả sau 7 ngày") qualifies a promise.
	policyScope = regexp.MustCompile(`\b(?:khi|neu|tru|ngoai tru|doi voi|sau|qua|bi|da|pin|phu kien|\d+)\b`)
	// A 100% discount on the product is not a price; "giảm 100% phí ship" is a real offer and stays.
	freeDiscount   = regexp.MustCompile(`\bgiam\s*(?:gia\s*)?(?:100|[1-9]\d{2,})\s*%`)
	freeDiscountOK = regexp.MustCompile(`\b(?:ship|phi|van chuyen|giao hang)\b`)
)

func foldVN(s string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	out, _, err := transform.String(t, strings.ReplaceAll(strings.ToLower(s), "đ", "d"))
	if err != nil {
		return strings.ToLower(s)
	}
	return out
}

// policyPolarity is "yes", "no" or "" for a return/warranty statement; "question? answer" takes the answer's.
func policyPolarity(folded string) string {
	if i := strings.LastIndex(folded, "?"); i >= 0 {
		answer := folded[i+1:]
		switch {
		case answerNo.MatchString(answer):
			return "no"
		case answerYes.MatchString(answer):
			return "yes"
		}
		return ""
	}
	if policyNo.MatchString(folded) {
		if policyScope.MatchString(folded) {
			return ""
		}
		return "no"
	}
	if policyYes.MatchString(folded) {
		return "yes"
	}
	return ""
}

func policyKindsOf(folded string) []string {
	var kinds []string
	for kind, rx := range policyKinds {
		if rx.MatchString(folded) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// checkClaimRules refuses a claim that is a 100% product discount or contradicts another live claim of the
// product. Rejected and archived claims never count; the claim being edited (selfID) is not its own sibling.
func checkClaimRules(text, selfID string, siblings []domain.Claim) error {
	folded := foldVN(text)
	if freeDiscount.MatchString(folded) && !freeDiscountOK.MatchString(folded) {
		return invalid("Dòng “%s”: giảm từ 100%% trở lên thì sản phẩm thành miễn phí. Hãy sửa mức giảm, hoặc ghi rõ là giảm phí ship.", text)
	}
	polarity := policyPolarity(folded)
	if polarity == "" {
		return nil
	}
	kinds := policyKindsOf(folded)
	if len(kinds) == 0 {
		return nil
	}
	for _, other := range siblings {
		if other.ID == selfID || (other.Status != domain.ClaimStatusDraft && other.Status != domain.ClaimStatusApproved) {
			continue
		}
		otherFolded := foldVN(other.Text)
		otherPolarity := policyPolarity(otherFolded)
		if otherPolarity == "" || otherPolarity == polarity {
			continue
		}
		for _, kind := range kinds {
			if policyKinds[kind].MatchString(otherFolded) {
				return invalid("Dòng “%s” mâu thuẫn với dòng “%s” đã có. Hãy giữ một trong hai.", text, other.Text)
			}
		}
	}
	return nil
}
