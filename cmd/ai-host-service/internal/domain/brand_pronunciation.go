package domain

import (
	"fmt"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// CheckBrandPronunciation validates the (brand, pronunciation) pair that will be stored. A pronunciation needs a
// brand, and it must not still contain the brand itself: the Runtime replaces the brand by its pronunciation in
// spoken text, so a pronunciation holding the brand would be substituted again.
func CheckBrandPronunciation(brand, pron string) error {
	if pron == "" {
		return nil
	}
	if strings.TrimSpace(brand) == "" {
		return fmt.Errorf("%w: Hãy nhập tên thương hiệu trước khi nhập cách đọc thương hiệu", ErrProductInvalid)
	}
	if containsWords(foldWords(pron), foldWords(brand)) {
		return fmt.Errorf("%w: Cách đọc không được chứa lại tên thương hiệu, hãy viết theo âm đọc, ví dụ Lai-ven-to", ErrProductInvalid)
	}
	return nil
}

// ResolveBrandPronunciation merges a create or update with the stored pair and validates the result. The repository
// calls it with the values read under the product row lock, in the transaction that writes, so two concurrent
// updates cannot each pass with a pair the other one then breaks. Clearing the brand without sending a
// pronunciation clears the pronunciation too (in.BrandPronunciation becomes "").
func ResolveBrandPronunciation(storedBrand, storedPron string, in *ProductInput) error {
	if in.Brand == nil && in.BrandPronunciation == nil {
		return nil
	}
	brand, pron := storedBrand, storedPron
	if in.Brand != nil {
		brand = *in.Brand
	}
	if in.BrandPronunciation != nil {
		pron = *in.BrandPronunciation
	}
	if strings.TrimSpace(brand) == "" && in.BrandPronunciation == nil && pron != "" {
		cleared := ""
		in.BrandPronunciation = &cleared
		return nil
	}
	return CheckBrandPronunciation(brand, pron)
}

// foldWords lowercases, drops Vietnamese diacritics (đ becomes d) and splits on anything that is not a letter or digit.
func foldWords(s string) []string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			continue
		case r == 'đ':
			b.WriteRune('d')
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	return strings.Fields(b.String())
}

func containsWords(haystack, needle []string) bool {
	if len(needle) == 0 {
		return false
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j, word := range needle {
			if haystack[i+j] != word {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}
