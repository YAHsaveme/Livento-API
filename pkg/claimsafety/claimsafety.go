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

var urlPrefix = regexp.MustCompile(`(?i)\b(?:[a-z][a-z0-9+.-]*://|www\.)`)
var bareDomain = regexp.MustCompile(`(?:^|[^\p{L}\p{M}\p{N}-])([a-zA-Z0-9-]+(?:\.[a-zA-Z0-9-]+)+)`)
var domainExtension = regexp.MustCompile(`^[a-z]{2,63}$`)

// A Vietnamese mobile has nine digits after 0 or +84. A landline starts with area code 2 and has ten.
var phone = regexp.MustCompile(`(?:\+\s*84\)?[ .-]*(?:\(0\)[ .-]*)?|0[ .-]*)([235789]\d*(?:[ .)\-]+\d+)*)`)
var hotline = regexp.MustCompile(`\b1[89]00(?:[ .-]?\d){4}(?:(?:[ .-]?\d){2})?\b`)
var hotlineCurrencySuffix = regexp.MustCompile(`^\s*(?:d|vnd|dong)\b`)

// A 100% (or more) discount on the product is not a price; "giảm 100% phí ship" is a real offer and stays.
const freePercent = `0*[1-9]\d{2,}(?:[.,]\d+)?\s*%`

var freeDiscount = regexp.MustCompile(`\b(?:(giam)\s*(?:gia\s*)?|chiet\s+khau|discount)\s*:?\s*(?:toi\s+da\s+|(?:len\s+)?den\s+|toi\s+|up\s+to\s+)?` + freePercent)
var freePercentOff = regexp.MustCompile(`\b` + freePercent + `\s*off\b`)
var shippingDiscount = regexp.MustCompile(`^\s*(?:phi\s+)?(?:ship(?:ping)?|van chuyen|giao hang)\b`)

var profanityFolded = regexp.MustCompile(`\b(?:dit\s+(?:con\s+)?me|dcm|dkm|dmm|vcl|vkl|vcc|clgt|cmn|fuck\w*|motherfuck\w*|shit|bitch\w*|asshole|cunt|bastard)\b`)
var profanityPhraseExact = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{M}\p{N}_])đ[ụù]\s+m[áẹ](?:$|[^\p{L}\p{M}\p{N}_])`)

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

// Allow material connectors and match accented and unaccented spellings explicitly.
// Require a qualifier for "da", which can mean skin or leather.
var materialAfterPercent = regexp.MustCompile(`(?i)^\s*` +
	`(?:(?:v[ảa]i|ch[ấa]t(?:\s+li[ệe]u)?|(?:l[àa]m\s+)?t[ừu]|b[ằa]ng|s[ợo]i|nguy[êe]n\s+li[ệe]u)\s+)*` +
	`(?:` +
	`da\s+(?:th[ậa]t|b[òo]|c[ừu]u|d[êe]|l[ộo]n|pu|t[ổo]ng\s+h[ợo]p)|` +
	`cotton|len|lụa|lua|nh[ôo]m|g[ỗo]|inox|th[ée]p|b[ạa]c|v[àa]ng|polyester|nylon|linen|lanh|` +
	`cao\s+su|nh[ựu]a|th(?:ủy|uỷ|uy)\s+tinh|s[ứu]|t[ơo]\s+t[ằa]m|organic)(?:$|[^\p{L}\p{M}\p{N}_])`)
var promiseBeforePercent = regexp.MustCompile(`\b(?:hieu\s+qua|hoan\s+tien)\s*:?\s*$`)
var promiseAfterPercent = regexp.MustCompile(`^\s*(?:khoi|nguyen\s+chat)\b`)

var wordPattern = regexp.MustCompile(`[\p{L}\p{M}\p{N}]+`)
var htmlTag = regexp.MustCompile(`(?i)<!--(?:[^-]|-[^-]|--[^>])*-->|<!doctype\s+[^>]*>|</[a-z][a-z0-9:-]*\s*>|` +
	`<[a-z][a-z0-9:-]*(?:\s+(?:[^<>"']|"[^"]*"|'[^']*')*|/)>|` +
	`<(?:a|abbr|acronym|address|area|article|aside|audio|b|base|bdi|bdo|big|blockquote|body|br|button|canvas|caption|center|cite|code|col|colgroup|data|datalist|dd|del|details|dfn|dialog|div|dl|dt|` +
	`em|embed|fieldset|figcaption|figure|font|footer|form|frame|frameset|h[1-6]|head|header|hgroup|hr|html|i|iframe|img|input|ins|kbd|label|legend|li|link|main|map|mark|math|menu|meta|meter|nav|nobr|` +
	`noframes|noscript|object|ol|optgroup|option|output|p|param|picture|pre|progress|q|rp|rt|ruby|s|samp|script|search|section|select|slot|small|source|span|strike|strong|style|sub|summary|sup|` +
	`svg|table|tbody|td|template|textarea|tfoot|th|thead|time|title|tr|track|tt|u|ul|var|video|wbr)>`)
var htmlLineBreak = regexp.MustCompile(`(?i)^</?(?:br|p|div|li|tr|td|h[1-6])(?:[\s/>])`)
var keycapEmoji = regexp.MustCompile(`[0-9#*]\x{FE0F}?\x{20E3}`)
var emojiPresentation = regexp.MustCompile(`[\x{00A9}\x{00AE}\x{203C}\x{2049}\x{2122}\x{2139}\x{2194}-\x{2199}]\x{FE0F}`)

// Refusal returns the Vietnamese reason why text may never become a claim, or "" when it is allowed.
func Refusal(text string) string {
	folded, offs := form(text, true)
	if hasLink(text) || hasPhone(folded) {
		return MsgContact
	}
	if profanityFolded.MatchString(folded) || profanityPhraseExact.MatchString(text) || hasExactWord(text, profanityExact) {
		return MsgProfanity
	}
	for _, pattern := range []*regexp.Regexp{freeDiscount, freePercentOff} {
		for _, match := range pattern.FindAllStringSubmatchIndex(folded, -1) {
			if len(match) > 2 && match[2] >= 0 {
				word := strings.ToLower(text[offs[match[2]]:offs[match[3]]])
				if word != "giam" && word != "giảm" && word != "gia\u0309m" {
					continue
				}
			}
			// The shipping exception must describe this discount.
			if !shippingDiscount.MatchString(folded[match[1]:]) {
				return MsgDiscount
			}
		}
	}
	return ""
}

func hasLink(text string) bool {
	if urlPrefix.MatchString(text) {
		return true
	}
	for _, match := range bareDomain.FindAllStringSubmatchIndex(text, -1) {
		next, _ := utf8.DecodeRuneInString(text[match[3]:])
		complete := !unicode.IsLetter(next) && !unicode.IsMark(next) && !unicode.IsNumber(next) && next != '-'
		labels := strings.Split(strings.ToLower(text[match[2]:match[3]]), ".")
		last := len(labels) - 1
		for i := 1; i <= last; i++ {
			if i == last && !complete {
				break
			}
			switch labels[i] {
			case "com", "vn", "net", "org", "io", "xyz", "biz", "asia", "dev":
				return true
			case "co", "shop", "ly", "me", "store", "link", "site", "app", "info", "online":
				// These endings can be words after a sentence break, so require additional URL syntax.
				hasPathOrPort := i == last && (next == '/' || next == ':')
				hasExtension := i < last && (i+1 < last || complete) && domainExtension.MatchString(labels[i+1])
				if hasPathOrPort || hasExtension {
					return true
				}
			}
		}
	}
	return false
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
		if !hotlineCurrencySuffix.MatchString(folded[m[1]:]) {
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
		if strings.HasPrefix(phrase, "100") {
			if loc[0] > 1 && (folded[loc[0]-1] == '.' || folded[loc[0]-1] == ',') && isDigit(folded[loc[0]-2]) {
				continue // 100 is the fractional part of a different percentage
			}
			before, after := folded[:loc[0]], folded[loc[1]:]
			if !promiseBeforePercent.MatchString(before) && !promiseAfterPercent.MatchString(after) &&
				(shippingDiscount.MatchString(after) || materialAfterPercent.MatchString(text[end:])) {
				continue
			}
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
		if tag == "<S>" {
			return tag // the bare uppercase spelling also denotes a size
		}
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

const priceCurrency = `(?i)\s*(?:đồng|đ|vn[đd])(?:$|[^\p{L}\p{M}\p{N}_])`

var (
	priceDong           = regexp.MustCompile(`\b(\d{1,3}(?:[.,]\d{3})+|\d{4,})` + priceCurrency)
	priceCurrencySuffix = regexp.MustCompile(`^` + priceCurrency)
	priceK              = regexp.MustCompile(`\b(\d{1,4})\s*(?:k|nghin)`)
	priceMillion        = regexp.MustCompile(`\b(\d{1,4})(?:[.,](\d{1,3}))?\s*(?:trieu|tr)(\d{1,3})?`)
	priceKeyword        = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{M}\p{N}_])(?:gi[áa]|ch[ỉi]|c[òo]n)(?:\s+[\p{L}\p{M}]+){0,3}\s*[:=]?\s*$`)
)

// Prices returns VND amounts written with a currency unit or as shorthand near a price keyword.
func Prices(text string) []int64 {
	folded, offs := form(text, true)
	hasPriceContext := func(start, end int) bool {
		after := text[offs[end]:]
		if priceCurrencySuffix.MatchString(after) {
			return true
		}
		next, _ := utf8.DecodeRuneInString(after)
		if unicode.IsLetter(next) || unicode.IsMark(next) || unicode.IsNumber(next) || next == '_' {
			return false // the shorthand is part of a longer word, such as kg
		}
		return priceKeyword.MatchString(text[:offs[start]])
	}
	var out []int64
	for _, m := range priceDong.FindAllStringSubmatch(text, -1) {
		if v, err := strconv.ParseInt(strings.NewReplacer(".", "", ",", "").Replace(m[1]), 10, 64); err == nil {
			out = append(out, v)
		}
	}
	for _, m := range priceK.FindAllStringSubmatchIndex(folded, -1) {
		if !hasPriceContext(m[0], m[1]) {
			continue
		}
		if v, err := strconv.ParseInt(folded[m[2]:m[3]], 10, 64); err == nil {
			out = append(out, v*1000)
		}
	}
	for _, m := range priceMillion.FindAllStringSubmatchIndex(folded, -1) {
		if !hasPriceContext(m[0], m[1]) {
			continue
		}
		whole, err := strconv.ParseInt(folded[m[2]:m[3]], 10, 64)
		if err != nil {
			continue
		}
		var frac string
		if m[4] >= 0 {
			frac = folded[m[4]:m[5]]
		} else if m[6] >= 0 {
			frac = folded[m[6]:m[7]]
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

// PriceWarning warns when the claim contains prices and none match the catalog price.
func PriceWarning(text string, priceVND int64) string {
	prices := Prices(text)
	if len(prices) == 0 || slices.Contains(prices, priceVND) {
		return ""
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
