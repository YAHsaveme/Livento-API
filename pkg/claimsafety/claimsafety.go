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
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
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

var urlPattern = regexp.MustCompile(`(?i)\b(?:[a-z][a-z0-9+.-]*://|www\.)|(?:^|[^\p{L}\p{N}-])[a-z0-9-]+\.(?:com|vn|net|org|info|biz|io|xyz|ly|asia|co|me|shop|store|app|dev|online|site|link)(?:$|[^\p{L}\p{N}-])`)
// A Vietnamese mobile has nine digits after 0 or +84. A landline starts with area code 2 and has ten.
var phone = regexp.MustCompile(`(?:\+\s*84\)?[ .-]*(?:\(0\)[ .-]*)?|0[ .-]*)([235789]\d*(?:[ .)\-]+\d+)*)`)
var hotline = regexp.MustCompile(`\b1[89]00(?:[ .-]?\d){4}(?:(?:[ .-]?\d){2})?\b`)
var currencySuffix = regexp.MustCompile(`^\s*(?:d|vnd|dong)\b`)

// A 100% (or more) discount on the product is not a price; "giảm 100% phí ship" is a real offer and stays.
var freeDiscount = regexp.MustCompile(`\b(?:(?:giam\s*(?:gia\s*)?|chiet\s+khau|discount)\s*:?\s*(?:toi\s+da\s+|(?:len\s+)?den\s+|toi\s+|up\s+to\s+)?0*[1-9]\d{2,}(?:[.,]\d+)?\s*%|0*[1-9]\d{2,}(?:[.,]\d+)?\s*%\s*off\b)`)
var shippingDiscount = regexp.MustCompile(`^\s*(?:phi\s+)?(?:ship(?:ping)?|van chuyen|giao hang)\b`)

var profanityFolded = regexp.MustCompile(`\b(?:dit\s+(?:con\s+)?me|du\s+ma|dcm|dkm|dmm|vcl|vkl|vcc|clgt|cmn|fuck\w*|motherfuck\w*|shit|bitch\w*|asshole|cunt|bastard)\b`)
// Exact lower-case words whose folded form is a common word (lồn/lớn, cặc/các, đéo/đeo, đụ/du, đĩ/đi, đm/dm).
var profanityExact = map[string]bool{"lồn": true, "buồi": true, "cặc": true, "đéo": true, "đụ": true, "địt": true, "đĩ": true, "đm": true, "đmm": true, "cứt": true}

var riskFolded = regexp.MustCompile(`\b(?:` +
	// health / medical
	`chua\s+(?:benh|khoi|tri|dut|lanh|het|dau|mun|viem)|khoi\s+(?:benh|han|hoan toan)|het\s+benh|lanh\s+benh|dieu\s+tri|tri\s+(?:dut\s+diem|dut|khoi|benh|tan goc|lieu)|dut\s+diem|dac\s+tri|` +
	`(?:ngan\s+ngua|phong\s+ngua|chong|tri|chua)\s+ung\s+thu|ung\s+thu|thay\s+the\s+thuoc|thay\s+thuoc|` +
	// absolute / superlative
	`tuyet\s+doi|cam\s+ket|tot\s+nhat|so\s+(?:1|mot)|re\s+nhat|duy\s+nhat|hang\s+dau|dinh\s+nhat|number\s+one|the\s+best|best` +
	`)\b|\b100(?:[.,]0+)?\s*%|#\s?1\b`)
// "chữa" alone (the folded "chua" is also "chưa" not yet / "chứa" contains).
var riskExact = map[string]bool{"chữa": true}

var wordPattern = regexp.MustCompile(`[\p{L}\p{M}\p{N}]+`)
var htmlTag = regexp.MustCompile(`<!--(?:[^-]|-[^-]|--[^>])*-->|(?i:<!doctype\s+[^>]*>)|</?[a-zA-Z][a-zA-Z0-9:-]*(?:\s+(?:[^<>"']|"[^"]*"|'[^']*')*)?\s*/?>`)
var htmlLineBreak = regexp.MustCompile(`(?i)^</?(?:br|p|div|li|tr|td|h[1-6])(?:[\s/>])`)
var keycapEmoji = regexp.MustCompile(`[0-9#*]\x{FE0F}?\x{20E3}`)
var emojiPresentation = regexp.MustCompile(`[\x{00A9}\x{00AE}\x{203C}\x{2049}\x{2122}\x{2139}\x{2194}-\x{2199}]\x{FE0F}`)

// Refusal returns the Vietnamese reason why text may never become a claim, or "" when it is allowed.
func Refusal(text string) string {
	folded := Fold(text)
	if urlPattern.MatchString(text) || hasPhone(folded) {
		return MsgContact
	}
	if profanityFolded.MatchString(folded) || hasExactWord(text, profanityExact) {
		return MsgProfanity
	}
	for _, match := range freeDiscount.FindAllStringIndex(folded, -1) {
		// The shipping exception must describe this discount.
		if !shippingDiscount.MatchString(folded[match[1]:]) {
			return MsgDiscount
		}
	}
	return ""
}

func hasPhone(folded string) bool {
	for _, m := range phone.FindAllStringSubmatchIndex(folded, -1) {
		start := m[0]
		// A digit after a decimal or grouping separator can be part of a price.
		if (start > 0 && isDigit(folded[start-1])) || (start > 1 &&
			(folded[start-1] == '.' || folded[start-1] == ',') && isDigit(folded[start-2])) {
			continue
		}
		digits := folded[m[2]:m[3]]
		length := 9
		if digits[0] == '2' {
			length = 10
		}
		if hasDigitPrefix(digits, length) {
			return true
		}
	}
	for _, m := range hotline.FindAllStringIndex(folded, -1) {
		if !currencySuffix.MatchString(folded[m[1]:]) {
			return true
		}
	}
	return false
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// A complete phone may be followed by another number separated by whitespace ("0912345678 12 tháng").
func hasDigitPrefix(s string, length int) bool {
	n := 0
	for _, group := range strings.FieldsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
		n += len(group)
		if n >= length {
			return n == length
		}
	}
	return false
}

func hasExactWord(text string, words map[string]bool) bool {
	lower := strings.ToLower(text)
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
	var matchedCures []int
	for _, loc := range riskFolded.FindAllStringIndex(folded, -1) {
		start, end := offs[loc[0]], offs[loc[1]]
		phrase := text[start:end]
		if strings.HasPrefix(phrase, "100") && loc[0] > 1 &&
			(folded[loc[0]-1] == '.' || folded[loc[0]-1] == ',') && isDigit(folded[loc[0]-2]) {
			continue // 100 is the fractional part of a different percentage
		}
		if strings.HasPrefix(folded[loc[0]:], "chua ") {
			first, _, _ := strings.Cut(phrase, " ")
			switch strings.ToLower(first) {
			case "chua", "chữa":
				matchedCures = append(matchedCures, start)
			default:
				continue
			}
		}
		add(phrase)
	}
	lower, loffs := form(text, false)
	for _, loc := range wordPattern.FindAllStringIndex(lower, -1) {
		if riskExact[lower[loc[0]:loc[1]]] && !slices.Contains(matchedCures, loffs[loc[0]]) {
			add(text[loffs[loc[0]]:loffs[loc[1]]])
		}
	}
	return out
}

// RiskMessage is the HTTP 409 CLAIM_RISK_CONFIRMATION_REQUIRED message.
func RiskMessage(phrases []string) string {
	return "Thông tin này có câu dễ bị coi là quảng cáo quá mức: «" + strings.Join(phrases, "», «") + "». Bạn chắc chắn thông tin này đúng?"
}

// isEmoji covers pictographs, flags, dingbats, and the symbols used in common emoji sequences.
func isEmoji(r rune) bool {
	return r >= 0x1F000 && r <= 0x1FAFF || r >= 0x2600 && r <= 0x27BF ||
		r >= 0x2B05 && r <= 0x2B07 || r == 0x2B50 || r == 0x2B55 ||
		r == 0x231A || r == 0x231B || r >= 0x23E9 && r <= 0x23F3 || r == 0x23F8 || r == 0x23F9 || r == 0x23FA ||
		r >= 0xE0020 && r <= 0xE007F || r == 0xFE0F || r == 0xFE0E || r == 0x20E3 ||
		r == 0x200B || r == 0x200C || r == 0x200D || r == 0x2060 || r == 0xFEFF
}

// Clean removes markup and emoji, preserves ordinary text, and collapses whitespace.
func Clean(s string) (string, bool) {
	if !utf8.ValidString(s) {
		return "", false
	}
	s = htmlTag.ReplaceAllStringFunc(html.UnescapeString(s), func(tag string) string {
		if htmlLineBreak.MatchString(tag) {
			return " "
		}
		return ""
	})
	s = keycapEmoji.ReplaceAllString(s, "")
	s = emojiPresentation.ReplaceAllString(s, "")
	var clean strings.Builder
	space := false
	for _, r := range s {
		switch {
		case r == unicode.ReplacementChar:
			return "", false
		case unicode.IsSpace(r):
			space = true
		case unicode.IsControl(r):
			return "", false
		case isEmoji(r):
			continue
		default:
			if space && clean.Len() > 0 {
				clean.WriteByte(' ')
			}
			space = false
			clean.WriteRune(r)
		}
	}
	return clean.String(), true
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

// PriceWarning returns one warning when a price written in the claim differs from the catalog price.
func PriceWarning(text string, priceVND int64) string {
	for _, p := range Prices(text) {
		if p != priceVND {
			return fmt.Sprintf("Giá trong ý «%s» khác giá bán đã nhập (%s đ).", text, FormatVND(priceVND))
		}
	}
	return ""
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
