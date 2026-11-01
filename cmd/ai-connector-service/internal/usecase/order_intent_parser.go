package usecase

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"golang.org/x/text/unicode/norm"
)

// ParsedOrderIntent is the verdict of the pure "chốt qua comment" parser. Considered=false means the comment does
// not start with the closing form at all: nothing is stored and the comment only goes on to normal Q&A.
// Code is the configured code (upper case) or ""; Quantity is 1..10 for recorded, else 0. Reason is a fixed code,
// never viewer text.
type ParsedOrderIntent struct {
	Considered bool
	Status     domain.OrderIntentStatus
	Code       string
	Quantity   int
	Reason     string
}

var (
	orderDecimalComma = regexp.MustCompile(`\b(\d+),(\d+)\b`)
	// 9+ digits, single space/dot/dash separators allowed, not starting inside a code token like "A1234567".
	orderPhone     = regexp.MustCompile(`(?:^|[^a-z0-9])\+?\d(?:[ .\-]?\d){8,}`)
	orderEmail     = regexp.MustCompile(`[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`)
	orderURL       = regexp.MustCompile(`https?:|www\.|\b[a-z0-9\-]+\.(?:com|vn|net|org|me|io|ly|co|shop|link)\b`)
	orderCodeShape = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,7}$`)
	// The quantity is only the token right after the code: digits, optionally "x2" or a unit suffix ("3c", "2cai").
	orderQuantity = regexp.MustCompile(`^x?(\d+)(?:c|cai|sp|bo|chiec|hop|goi|cuon)?$`)
	// Looks like a number but is not a whole positive count: negative or decimal.
	orderNumeric = regexp.MustCompile(`^[x\-]?\d+(?:[.,]\d+)?$`)

	// At most one greeting (or polite "dạ"/"vâng") before the (optional) pronoun; two-token forms are tried first.
	orderGreetings = [][]string{
		{"chao", "shop"}, {"shop", "oi"}, {"sop", "oi"}, {"ad", "oi"}, {"admin", "oi"}, {"chi", "oi"},
		{"chao", "chi"}, {"chao", "ad"}, {"shop"}, {"ad"}, {"da"}, {"vang"},
	}
	orderPronouns  = map[string]bool{"em": true, "minh": true, "e": true, "chi": true, "anh": true, "tui": true, "toi": true}
	orderNegations = map[string]bool{"khong": true, "ko": true, "k": true, "kg": true, "hong": true, "hok": true, "chua": true}
	// Matched on the ORIGINAL token (with diacritics), so "thứ 6", "đưa", "dừa" or a name "Huy" are not excluded.
	orderJokesRaw = map[string]bool{"đùa": true, "thử": true}
	// Question words: folded, or with diacritics where the plain form is a common product word ("dầu", "máy").
	orderQuestionsRaw = map[string]bool{"mấy": true, "đâu": true}
	// "chốt lại giá", "chốt lịch", "chốt sổ", "chốt hạ giá": not an order.
	orderNotOrderAfterChot = map[string]bool{"lai": true, "gia": true, "lich": true, "so": true, "ha": true}
	orderChangeTargets     = map[string]bool{"size": true, "sz": true, "mau": true, "sang": true, "qua": true, "thanh": true}
)

// foldOrderText drops diacritics and maps d-stroke to d (input already lower case).
func foldOrderText(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if r == 'đ' {
			r = 'd'
		}
		b.WriteRune(r)
	}
	return b.String()
}

func lowerOrderText(s string) string {
	return norm.NFC.String(strings.ToLower(norm.NFKC.String(s)))
}

// normalizeOrderText applies NFKC, lower case, d-stroke -> d, strips diacritics and collapses whitespace.
func normalizeOrderText(s string) string {
	return strings.Join(strings.Fields(foldOrderText(lowerOrderText(s))), " ")
}

// orderTokens splits the lower-cased text into aligned token pairs: the original (raw, with diacritics) and the
// folded form the grammar matches on.
func orderTokens(lowered string) (raw, toks []string) {
	lowered = orderDecimalComma.ReplaceAllString(lowered, "$1.$2")
	fields := strings.FieldsFunc(lowered, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(",;!()[]{}|", r)
	})
	for _, t := range fields {
		t = strings.TrimLeft(strings.TrimRight(t, ".:~"), ":~#")
		f := foldOrderText(t)
		if t != "" && f != "" {
			raw, toks = append(raw, t), append(toks, f)
		}
	}
	return raw, toks
}

func matchOrderPrefix(toks []string, forms [][]string) int {
	for _, g := range forms {
		if len(toks) < len(g) {
			continue
		}
		match := true
		for k, w := range g {
			if toks[k] != w {
				match = false
				break
			}
		}
		if match {
			return len(g)
		}
	}
	return 0
}

var orderPronounPhrases = [][]string{{"cho", "em"}, {"cho", "minh"}, {"cho", "e"}, {"cho", "chi"}, {"cho", "anh"}, {"cho", "tui"}, {"cho", "toi"}}

func skipOrderGreeting(toks []string) int {
	return matchOrderPrefix(toks, orderGreetings)
}

func hasOrderDigit(s string) bool {
	return strings.ContainsAny(s, "0123456789")
}

// ParseOrderComment classifies one approved comment against the session's configured codes (upper case code ->
// accepting). Form: [greeting] [pronoun] chốt [đơn] [mã] <CODE> [quantity 1..10] [ignored extra words].
func ParseOrderComment(text string, codes map[string]bool) ParsedOrderIntent {
	lowered := lowerOrderText(text)
	n := strings.Join(strings.Fields(foldOrderText(lowered)), " ")
	if !strings.Contains(n, "chot") {
		return ParsedOrderIntent{}
	}
	raw, toks := orderTokens(lowered)
	i := skipOrderGreeting(toks)
	if p := matchOrderPrefix(toks[i:], orderPronounPhrases); p > 0 {
		i += p
	} else if i < len(toks) && orderPronouns[toks[i]] {
		i++
	}
	if i >= len(toks) || toks[i] != "chot" {
		return ParsedOrderIntent{}
	}
	chotAt := i
	i++
	if i < len(toks) && toks[i] == "don" {
		i++
	}
	if i < len(toks) && toks[i] == "ma" {
		i++
	}

	out := ParsedOrderIntent{Considered: true, Status: domain.OrderIntentIgnored}
	verdict := func(status domain.OrderIntentStatus, reason string) ParsedOrderIntent {
		out.Status, out.Reason = status, reason
		return out
	}

	// Whole-comment exclusions: none of these is ever counted.
	if strings.Contains(n, "?") {
		return verdict(domain.OrderIntentIgnored, "question")
	}
	if strings.ContainsAny(n, "\"“”«»") {
		return verdict(domain.OrderIntentIgnored, "quoted")
	}
	if chotAt+1 < len(toks) && orderNotOrderAfterChot[toks[chotAt+1]] {
		return verdict(domain.OrderIntentIgnored, "not_order_phrase")
	}
	chots := 0
	for k, t := range toks {
		switch {
		case t == "chot":
			chots++
		case t == "sao" || t == "nhieu" || orderQuestionsRaw[raw[k]] || (t == "the" && k+1 < len(toks) && toks[k+1] == "nao"):
			return verdict(domain.OrderIntentIgnored, "question")
		case orderNegations[t]:
			return verdict(domain.OrderIntentIgnored, "negation")
		// "hủy" with its diacritics, or plain "huy" only as "huy đơn"/"huy chốt" (a name "Huy" is not a cancel).
		case raw[k] == "hủy" || raw[k] == "huỷ" || (t == "huy" && k+1 < len(toks) && (toks[k+1] == "don" || toks[k+1] == "chot")):
			return verdict(domain.OrderIntentIgnored, "cancel")
		case t == "doi" && k+1 < len(toks) && orderChangeTargets[toks[k+1]]:
			return verdict(domain.OrderIntentIgnored, "change")
		case t == "test" || orderJokesRaw[raw[k]]:
			return verdict(domain.OrderIntentIgnored, "joke_or_test")
		case t == "vd" || (t == "vi" && k+1 < len(toks) && toks[k+1] == "du"):
			return verdict(domain.OrderIntentIgnored, "quoted")
		}
	}
	if chots > 1 {
		return verdict(domain.OrderIntentIgnored, "multiple_chot")
	}
	configured := 0
	for _, t := range toks[i:] {
		if _, ok := codes[strings.ToUpper(t)]; ok {
			configured++
		}
	}
	if configured > 1 {
		return verdict(domain.OrderIntentIgnored, "multiple_codes")
	}
	private := orderPhone.MatchString(n) || orderEmail.MatchString(n) || orderURL.MatchString(n)

	if i >= len(toks) {
		if private {
			return verdict(domain.OrderIntentNeedsReview, "private_details")
		}
		return verdict(domain.OrderIntentNeedsInfo, "missing_code")
	}
	code := strings.ToUpper(toks[i])
	accepting, known := codes[code]
	if !known {
		switch {
		case private:
			return verdict(domain.OrderIntentNeedsReview, "private_details")
		case orderCodeShape.MatchString(code) && hasOrderDigit(code):
			return verdict(domain.OrderIntentIgnored, "unknown_code")
		default:
			return verdict(domain.OrderIntentNeedsInfo, "missing_code")
		}
	}
	if !accepting {
		return verdict(domain.OrderIntentIgnored, "not_accepting")
	}
	out.Code = code
	if private {
		return verdict(domain.OrderIntentNeedsReview, "private_details")
	}
	quantity := 1
	if i+1 < len(toks) {
		q := toks[i+1]
		if m := orderQuantity.FindStringSubmatch(q); m != nil {
			if len(m[1]) > 3 {
				return verdict(domain.OrderIntentNeedsReview, "quantity_invalid")
			}
			v, err := strconv.Atoi(m[1])
			if err != nil || v == 0 {
				return verdict(domain.OrderIntentNeedsReview, "quantity_invalid")
			}
			if v > 10 {
				return verdict(domain.OrderIntentNeedsReview, "quantity_out_of_range")
			}
			quantity = v
		} else if orderNumeric.MatchString(q) {
			return verdict(domain.OrderIntentNeedsReview, "quantity_invalid")
		}
	}
	out.Quantity = quantity
	return verdict(domain.OrderIntentRecorded, "")
}
