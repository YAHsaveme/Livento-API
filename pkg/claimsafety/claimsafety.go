// Package claimsafety holds the server-side checks of a product claim (a sentence the live AI host may speak). Both claim
// paths use it: the product editor (ai-host-service) and product intake commit (ai-connector-service).
//
// Matching runs on a folded copy of the text (lower case, Vietnamese diacritics removed, đ -> d), so a merchant who types
// without diacritics is caught too. Words that only differ from a common word by their diacritics are matched on the
// lower-cased text instead (e.g. "lồn" vs "lớn"/"lon").
package claimsafety

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Refusal messages (HTTP 400 CLAIM_TEXT_NOT_ALLOWED).
const (
	MsgContact   = "Không ghi số điện thoại hoặc đường link vào thông tin cho người dẫn AI."
	MsgProfanity = "Thông tin có từ ngữ không phù hợp."
	MsgDiscount  = "Mức giảm phải dưới 100%."
)

var foldTable = func() map[rune]rune {
	t := map[rune]rune{'đ': 'd'}
	for base, variants := range map[rune]string{
		'a': "àáạảãâầấậẩẫăằắặẳẵ",
		'e': "èéẹẻẽêềếệểễ",
		'i': "ìíịỉĩ",
		'o': "òóọỏõôồốộổỗơờớợởỡ",
		'u': "ùúụủũưừứựửữ",
		'y': "ỳýỵỷỹ",
	} {
		for _, r := range variants {
			t[r] = base
		}
	}
	return t
}()

// form returns the matching form of s and, for each of its bytes, the byte offset in s of the rune it came from
// (plus len(s) at the end), so a match can be quoted from the original text.
func form(s string, fold bool) (string, []int) {
	var b strings.Builder
	offs := make([]int, 0, len(s)+1)
	for i, r := range s {
		if fold && unicode.Is(unicode.Mn, r) {
			continue // a combining accent of a decomposed letter
		}
		r = unicode.ToLower(r)
		if f, ok := foldTable[r]; ok && fold {
			r = f
		}
		n := b.Len()
		b.WriteRune(r)
		for ; n < b.Len(); n++ {
			offs = append(offs, i)
		}
	}
	return b.String(), append(offs, len(s))
}

// Fold lower-cases s and removes Vietnamese diacritics (đ -> d).
func Fold(s string) string {
	f, _ := form(s, true)
	return f
}

var urlPattern = regexp.MustCompile(`https?://|\bwww\.|\b[a-z0-9-]+\.(?:com|vn|net|org|info|biz|io|xyz|ly|asia)\b`)
// A local number: 0 then digit groups of at least 2 (0912 345 678, 0912.345.678, 024-3123-4567).
// A group after a digit and "." or "," (2.000.000.000) is part of a price, not the start of a number.
var phoneLocal = regexp.MustCompile(`(?:^|[^\d.,])(0\d{2,}(?:[ .\-]\d{2,})*)`)
// An international number: +84 912 345 678, (+84) 912345678.
var phoneIntl = regexp.MustCompile(`\(?\+\s?84\)?((?:[ .\-]?\d+)+)`)
// A 1800/1900 hotline written with a separator (1900 1234, 1800.6789); "19000000" is a price, not a hotline.
var hotline = regexp.MustCompile(`\b1[89]00[ .\-]\d{3,4}(?:[ .\-]?\d{1,3})?\b`)

// A 100% (or more) discount on the product is not a price; "giảm 100% phí ship" is a real offer and stays.
var freeDiscount = regexp.MustCompile(`\bgiam\s*(?:gia\s*)?(?:100|[1-9]\d{2,})\s*%`)
var freeDiscountOK = regexp.MustCompile(`\b(?:ship|phi|van chuyen|giao hang)\b`)

var profanityFolded = regexp.MustCompile(`\b(?:dit\s+(?:con\s+)?me|du\s+ma|dcm|dkm|dmm|vcl|vkl|vcc|clgt|cmn|fuck\w*|motherfuck\w*|shit|bitch\w*|asshole|cunt|bastard)\b`)
// Exact lower-case words whose folded form is a common word (lồn/lớn, cặc/các, đéo/đeo, đụ/du, đĩ/đi, đm/dm).
var profanityExact = map[string]bool{"lồn": true, "buồi": true, "cặc": true, "đéo": true, "đụ": true, "địt": true, "đĩ": true, "đm": true, "đmm": true, "cứt": true}

var riskFolded = regexp.MustCompile(`\b(?:` +
	// health / medical
	`chua\s+(?:benh|khoi|tri|dut|lanh|het)|khoi\s+(?:benh|han|hoan toan)|het\s+benh|lanh\s+benh|dieu\s+tri|tri\s+(?:dut|khoi|benh|tan goc|lieu)|dut\s+diem|dac\s+tri|` +
	`(?:ngan\s+ngua|phong\s+ngua|chong|tri|chua)\s+ung\s+thu|ung\s+thu|thay\s+the\s+thuoc|thay\s+thuoc|` +
	// absolute / superlative
	`tuyet\s+doi|cam\s+ket|tot\s+nhat|so\s+(?:1|mot)|re\s+nhat|duy\s+nhat|hang\s+dau|dinh\s+nhat|number\s+one|the\s+best|best` +
	`)\b|\b100\s*%|#\s?1\b`)
// "chữa" alone (the folded "chua" is also "chưa" not yet / "chứa" contains).
var riskExact = map[string]bool{"chữa": true}

var wordPattern = regexp.MustCompile(`[\p{L}\p{M}\p{N}]+`)
var htmlTag = regexp.MustCompile(`</?[a-zA-Z][^<>]*>`)

// Refusal returns the Vietnamese reason why text may never become a claim, or "" when it is allowed.
func Refusal(text string) string {
	folded := Fold(text)
	if urlPattern.MatchString(folded) || hasPhone(folded) {
		return MsgContact
	}
	if profanityFolded.MatchString(folded) || hasExactWord(text, profanityExact) {
		return MsgProfanity
	}
	if FreeDiscount(text) {
		return MsgDiscount
	}
	return ""
}

// FreeDiscount reports a product discount of 100% or more ("giảm 100%"), not a free-shipping offer.
func FreeDiscount(text string) bool {
	folded := Fold(text)
	return freeDiscount.MatchString(folded) && !freeDiscountOK.MatchString(folded)
}

func hasPhone(folded string) bool {
	for _, m := range phoneLocal.FindAllStringSubmatch(folded, -1) {
		if digitPrefix(m[1], 9, 11) {
			return true
		}
	}
	for _, m := range phoneIntl.FindAllStringSubmatch(folded, -1) {
		if digitPrefix(m[1], 9, 10) {
			return true
		}
	}
	return hotline.MatchString(folded)
}

// digitPrefix: some prefix of whole digit groups holds between min and max digits ("0912345678 12 tháng" is a phone).
func digitPrefix(s string, min, max int) bool {
	n := 0
	for _, group := range strings.FieldsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
		n += len(group)
		if n >= min && n <= max {
			return true
		}
		if n > max {
			return false
		}
	}
	return false
}

func hasExactWord(text string, words map[string]bool) bool {
	lower, _ := form(text, false)
	for _, w := range wordPattern.FindAllString(lower, -1) {
		if words[w] {
			return true
		}
	}
	return false
}

// RiskyPhrases returns the phrases (quoted from text, de-duplicated) that make a claim sound like a health or absolute
// promise; such a claim is allowed only after the owner confirms it.
func RiskyPhrases(text string) []string {
	out := []string{}
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if key := strings.ToLower(p); p != "" && !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	folded, offs := form(text, true)
	for _, loc := range riskFolded.FindAllStringIndex(folded, -1) {
		add(text[offs[loc[0]]:offs[loc[1]]])
	}
	lower, loffs := form(text, false)
	for _, loc := range wordPattern.FindAllStringIndex(lower, -1) {
		if riskExact[lower[loc[0]:loc[1]]] {
			add(text[loffs[loc[0]]:loffs[loc[1]]])
		}
	}
	return out
}

// RiskMessage is the HTTP 409 CLAIM_RISK_CONFIRMATION_REQUIRED message.
func RiskMessage(phrases []string) string {
	return "Thông tin này có câu dễ bị coi là quảng cáo quá mức: «" + strings.Join(phrases, "», «") + "». Bạn chắc chắn thông tin này đúng?"
}

// isEmoji: pictographs, flags and transport (1F000-1FAFF), misc symbols and dingbats (2600-27BF), arrows and stars
// such as ⭐ (2B00-2BFF), ⌚ ⏰ (2300-23FF), tag sequences, variation selectors, the zero-width joiner and the keycap mark.
func isEmoji(r rune) bool {
	return (r >= 0x1F000 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) || (r >= 0x2B00 && r <= 0x2BFF) ||
		(r >= 0x2300 && r <= 0x23FF) || (r >= 0xE0020 && r <= 0xE007F) || r == 0xFE0F || r == 0xFE0E || r == 0x200D || r == 0x20E3
}

// StripMarkup removes HTML tags (after decoding entities) and emoji. Letters, diacritics, digits and normal punctuation
// stay; the caller collapses whitespace.
func StripMarkup(s string) string {
	s = htmlTag.ReplaceAllString(html.UnescapeString(s), " ")
	return strings.Map(func(r rune) rune {
		if isEmoji(r) {
			return -1
		}
		return r
	}, s)
}

var (
	priceDong    = regexp.MustCompile(`\b(\d{1,3}(?:[.,]\d{3})+|\d{4,})\s*(?:d|vnd|dong)\b`)
	priceK       = regexp.MustCompile(`\b(\d{1,4})\s*(?:k|nghin|ngan)\b`)
	priceMillion = regexp.MustCompile(`\b(\d{1,4})(?:[.,](\d{1,3}))?\s*(?:tr|trieu)(\d{1,3})?\b`)
)

// Prices returns the VND amounts written in text: 150.000đ, 99.000 VND, 150k, 1tr2, 1,5 triệu.
func Prices(text string) []int64 {
	folded := Fold(text)
	var out []int64
	for _, m := range priceDong.FindAllStringSubmatch(folded, -1) {
		if v, err := strconv.ParseInt(strings.NewReplacer(".", "", ",", "").Replace(m[1]), 10, 64); err == nil {
			out = append(out, v)
		}
	}
	for _, m := range priceK.FindAllStringSubmatch(folded, -1) {
		if v, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			out = append(out, v*1000)
		}
	}
	for _, m := range priceMillion.FindAllStringSubmatch(folded, -1) {
		whole, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			continue
		}
		frac := m[2]
		if frac == "" {
			frac = m[3]
		}
		v := whole * 1_000_000
		if frac != "" {
			f, _ := strconv.ParseInt(frac, 10, 64)
			for i := len(frac); i < 6; i++ {
				f *= 10
			}
			v += f
		}
		out = append(out, v)
	}
	return out
}

// PriceWarning returns a warning when text names prices and none of them is priceVND (0 = unknown price: no warning).
func PriceWarning(text string, priceVND int64) string {
	prices := Prices(text)
	if priceVND <= 0 || len(prices) == 0 {
		return ""
	}
	for _, p := range prices {
		if p == priceVND {
			return ""
		}
	}
	return fmt.Sprintf("Giá trong ý «%s» khác giá bán đã nhập (%s đ).", text, FormatVND(priceVND))
}

// FormatVND writes 199000 as 199.000.
func FormatVND(v int64) string {
	s := strconv.FormatInt(v, 10)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(r)
	}
	return b.String()
}
