package usecase

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// A contradicting return/warranty pair no longer blocks a save: the Runtime planner leaves such claims out
// of the script (unsafe_claims). Only a 100% product discount is refused here.
var (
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

// checkClaimRules refuses a claim that is a 100% product discount.
func checkClaimRules(text string) error {
	folded := foldVN(text)
	if freeDiscount.MatchString(folded) && !freeDiscountOK.MatchString(folded) {
		return invalid("Dòng “%s”: giảm từ 100%% trở lên thì sản phẩm thành miễn phí. Hãy sửa mức giảm, hoặc ghi rõ là giảm phí ship.", text)
	}
	return nil
}
