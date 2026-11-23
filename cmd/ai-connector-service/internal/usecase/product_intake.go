package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/claimsafety"
	"golang.org/x/text/unicode/norm"
)

// Product intake: free text -> facts proposed by the Runtime (LLM) -> the merchant ticks -> approved claims.
// Nothing is stored by Extract; Commit is the only write and the tick is the approval. The text and the facts are NEVER logged.

// ProductIntakeFact is one fact proposed by the Runtime. Evidence is the verbatim source sentence the Runtime verified.
type ProductIntakeFact struct {
	Index    int      `json:"index"`
	Type     string   `json:"type"`
	Text     string   `json:"text"`
	Evidence string   `json:"evidence"`
	Flags    []string `json:"flags"`
}

type ProductIntakeDropped struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
	Label  string `json:"label,omitempty"` // Vietnamese reason from the newer Runtime (absent on an older one)
}

// ProductIntakeWarning is a do-not-block note from the Runtime (e.g. policy_period_conflict). Facts are indexes into Facts.
type ProductIntakeWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Facts   []int  `json:"facts"`
}

type ProductIntakeExtractResult struct {
	Facts        []ProductIntakeFact    `json:"facts"`
	DroppedCount int                    `json:"dropped_count"`
	Dropped      []ProductIntakeDropped `json:"dropped"`
	Warnings     []ProductIntakeWarning `json:"warnings"`
}

// ProductIntakeExtractor is the Runtime call (implemented by HTTPAIRuntimeClient). product is the product being filled in
// (its name and price), sent so the Runtime can flag facts about another product.
type ProductIntakeExtractor interface {
	ExtractProductIntake(ctx context.Context, text string, product domain.IntakeProduct) (*ProductIntakeExtractResult, error)
}

// ProductIntakeError carries the stable code and HTTP status the handler answers with.
type ProductIntakeError struct {
	Status     int
	Code       string
	Message    string
	RetryAfter time.Duration // set with 429
	Indexes    []int         // set with INTAKE_RISK_NOT_CONFIRMED, CLAIM_RISK_CONFIRMATION_REQUIRED, CLAIM_TEXT_NOT_ALLOWED: the facts concerned
	Phrases    []string      // set with CLAIM_RISK_CONFIRMATION_REQUIRED: the wording the server found risky
}

func (e *ProductIntakeError) Error() string { return e.Code }

func intakeErr(status int, code, message string) *ProductIntakeError {
	return &ProductIntakeError{Status: status, Code: code, Message: message}
}

const (
	intakeRateLimit  = 10
	intakeRateWindow = time.Hour
	// An LLM extraction of a long text outlives the 30 s default Runtime client timeout, but the answer must still fit inside the
	// request budget in front of it: AI_CONNECTOR_WRITE_TIMEOUT (60 s default) and nginx's 60 s proxy_read_timeout on /ai-runtime.
	// A Runtime reply slower than this counts as failed (502 INTAKE_LLM_FAILED) and gives the rate slot back.
	intakeExtractTimeout = 55 * time.Second

	intakeMaxEvidenceRunes   = 1000
	intakeMaxDroppedEntries  = 20
	intakeMaxDroppedReasonLn = 60
	intakeMaxDroppedLabelLn  = 120
	intakeMaxWarnings        = 10
	intakeMaxWarningMessage  = 300
)

var (
	intakeFlagPattern = regexp.MustCompile(`^[a-z_]{1,` + strconv.Itoa(domain.IntakeMaxFlagNameLength) + `}$`)
	intakeOrigins     = map[string]bool{"extracted": true, "edited": true, "manual": true}
)

// intakeLimiter is a per-workspace sliding window.
// ponytail: in memory, per ai-connector instance (one instance today); move to the shared Redis limiter if the service is scaled out.
type intakeLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	now    func() time.Time
	hits   map[string][]time.Time
}

func newIntakeLimiter(limit int, window time.Duration, now func() time.Time) *intakeLimiter {
	return &intakeLimiter{limit: limit, window: window, now: now, hits: map[string][]time.Time{}}
}

// take records one use and returns (true, 0), or (false, time until the oldest use leaves the window).
func (l *intakeLimiter) take(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	kept := l.hits[key][:0]
	for _, at := range l.hits[key] {
		if now.Sub(at) < l.window {
			kept = append(kept, at)
		}
	}
	if len(kept) >= l.limit {
		l.hits[key] = kept
		return false, l.window - now.Sub(kept[0])
	}
	l.hits[key] = append(kept, now)
	return true, 0
}

// refund gives back the most recent use (a Runtime failure must not cost the merchant a slot).
func (l *intakeLimiter) refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if hits := l.hits[key]; len(hits) > 0 {
		l.hits[key] = hits[:len(hits)-1]
	}
}

type ProductIntakeService struct {
	repo      domain.ProductIntakeRepository
	extractor ProductIntakeExtractor
	limiter   *intakeLimiter
	logger    *slog.Logger
}

func NewProductIntakeService(repo domain.ProductIntakeRepository, extractor ProductIntakeExtractor, logger *slog.Logger) *ProductIntakeService {
	if logger == nil {
		logger = slog.Default()
	}
	return &ProductIntakeService{repo: repo, extractor: extractor, logger: logger,
		limiter: newIntakeLimiter(intakeRateLimit, intakeRateWindow, time.Now)}
}

func intakeText(raw string, minRunes, maxRunes int) (string, bool) {
	text := strings.TrimSpace(norm.NFC.String(raw))
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return "", false
	}
	n := utf8.RuneCountInString(text)
	return text, n >= minRunes && n <= maxRunes
}

// claimText is the text of a claim that will be spoken: whitespace runs collapse to one space, control characters are refused.
func claimText(raw string, minRunes, maxRunes int) (string, bool) {
	text, ok := domain.CleanClaimText(raw)
	if !ok {
		return "", false
	}
	n := utf8.RuneCountInString(text)
	return text, n >= minRunes && n <= maxRunes
}

func validProductID(productID string) bool {
	_, err := uuid.Parse(productID)
	return err == nil
}

// Extract validates, checks the product belongs to the workspace, takes one slot of the 10-per-hour workspace budget and asks the Runtime.
func (s *ProductIntakeService) Extract(ctx context.Context, tenantID, productID, raw string) (*ProductIntakeExtractResult, error) {
	if !validProductID(productID) {
		return nil, intakeErr(http.StatusNotFound, "PRODUCT_NOT_FOUND", "Không tìm thấy sản phẩm.")
	}
	trimmed := strings.TrimSpace(raw)
	if utf8.RuneCountInString(trimmed) > domain.IntakeMaxExtractRunes || len(trimmed) > domain.IntakeMaxExtractBytes {
		return nil, intakeErr(http.StatusRequestEntityTooLarge, "INTAKE_TOO_LARGE", "Văn bản quá dài.")
	}
	text, ok := intakeText(raw, 1, domain.IntakeMaxExtractRunes)
	if !ok {
		return nil, intakeErr(http.StatusBadRequest, "INTAKE_INVALID", "Hãy dán văn bản mô tả sản phẩm.")
	}
	product, err := s.repo.IntakeProduct(ctx, tenantID, productID)
	if err != nil {
		return nil, fmt.Errorf("check product: %w", err)
	}
	if product == nil {
		return nil, intakeErr(http.StatusNotFound, "PRODUCT_NOT_FOUND", "Không tìm thấy sản phẩm.")
	}
	if allowed, wait := s.limiter.take(tenantID); !allowed {
		e := intakeErr(http.StatusTooManyRequests, "INTAKE_RATE_LIMITED", "Bạn đã dùng hết lượt tách thông tin trong giờ này. Hãy thử lại sau.")
		e.RetryAfter = wait
		return nil, e
	}
	out, err := s.extractor.ExtractProductIntake(ctx, text, *product)
	if err != nil {
		s.limiter.refund(tenantID) // the merchant got nothing: let them retry
		return nil, s.mapRuntimeError(tenantID, err)
	}
	return cleanIntakeResult(out), nil
}

// mapRuntimeError never logs or returns the Runtime body (it may echo merchant text).
func (s *ProductIntakeService) mapRuntimeError(tenantID string, err error) *ProductIntakeError {
	var pie *ProductIntakeError
	if errors.As(err, &pie) {
		return pie
	}
	status, code, message := http.StatusBadGateway, "INTAKE_LLM_FAILED", "Chưa tách được thông tin. Hãy thử lại."
	var httpErr *AIRuntimeHTTPError
	switch {
	case errors.As(err, &httpErr):
		switch httpErr.StatusCode {
		case http.StatusBadRequest:
			status, code, message = http.StatusBadRequest, "INTAKE_INVALID", "Văn bản không hợp lệ."
		case http.StatusRequestEntityTooLarge:
			status, code, message = http.StatusRequestEntityTooLarge, "INTAKE_TOO_LARGE", "Văn bản quá dài."
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable:
			status, code, message = http.StatusServiceUnavailable, "INTAKE_UNAVAILABLE", "Tính năng tách thông tin chưa sẵn sàng."
			// The Runtime answers 503 INTAKE_BUSY when its extraction slots are all taken: retryable, not "feature off".
			if httpErr.StatusCode == http.StatusServiceUnavailable && strings.Contains(httpErr.Detail, "INTAKE_BUSY") {
				code, message = "INTAKE_BUSY", "Hệ thống đang bận tách thông tin. Hãy thử lại sau ít phút."
			}
		}
		s.logger.Warn("product intake: runtime refused", "tenant_id", tenantID, "runtime_status", httpErr.StatusCode)
	case isTimeout(err):
		// A reply slower than the budget counts as a failed extraction (502), not as "Runtime unreachable".
		s.logger.Warn("product intake: runtime timed out", "tenant_id", tenantID)
	case errors.Is(err, domain.ErrAIRuntimeUnavailable):
		status, code, message = http.StatusServiceUnavailable, "INTAKE_UNAVAILABLE", "Tính năng tách thông tin chưa sẵn sàng."
		s.logger.Warn("product intake: runtime unreachable", "tenant_id", tenantID)
	default:
		s.logger.Warn("product intake: runtime answer unusable", "tenant_id", tenantID)
	}
	return intakeErr(status, code, message)
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

func truncateRunesTo(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// cleanIntakeLine drops control characters and collapses whitespace (Runtime text shown to the merchant).
func cleanIntakeLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// cleanIntakeResult is a defensive pass over the Runtime answer: only known types and sane text reach the Web, indexes are 0-based.
func cleanIntakeResult(in *ProductIntakeExtractResult) *ProductIntakeExtractResult {
	out := &ProductIntakeExtractResult{Facts: []ProductIntakeFact{}, Dropped: []ProductIntakeDropped{}, Warnings: []ProductIntakeWarning{}}
	if in == nil {
		return out
	}
	out.DroppedCount = in.DroppedCount
	for _, d := range in.Dropped {
		if len(out.Dropped) >= intakeMaxDroppedEntries {
			break
		}
		out.Dropped = append(out.Dropped, ProductIntakeDropped{Reason: truncateRunesTo(strings.TrimSpace(d.Reason), intakeMaxDroppedReasonLn), Count: d.Count,
			Label: truncateRunesTo(cleanIntakeLine(d.Label), intakeMaxDroppedLabelLn)})
	}
	rejected := 0
	remap := map[int]int{} // Runtime fact position -> index once the rejected facts are removed
	for pos, f := range in.Facts {
		text, ok := claimText(f.Text, domain.IntakeMinClaimRunes, domain.IntakeMaxClaimRunes)
		if !ok || !domain.IntakeClaimTypes[f.Type] || len(out.Facts) >= domain.IntakeMaxCommitFacts {
			rejected++
			continue
		}
		flags := []string{}
		for _, flag := range f.Flags {
			if intakeFlagPattern.MatchString(flag) && len(flags) < domain.IntakeMaxFlagsPerFact {
				flags = append(flags, flag)
			}
		}
		evidence := truncateRunesTo(strings.TrimSpace(f.Evidence), intakeMaxEvidenceRunes)
		remap[pos] = len(out.Facts)
		out.Facts = append(out.Facts, ProductIntakeFact{Index: len(out.Facts), Type: f.Type, Text: text, Evidence: evidence, Flags: flags})
	}
	for _, w := range in.Warnings {
		code, msg := strings.TrimSpace(w.Code), cleanIntakeLine(w.Message)
		if len(out.Warnings) >= intakeMaxWarnings || !intakeFlagPattern.MatchString(code) || msg == "" {
			continue
		}
		idx := []int{}
		for _, i := range w.Facts {
			if n, ok := remap[i]; ok {
				idx = append(idx, n)
			}
		}
		out.Warnings = append(out.Warnings, ProductIntakeWarning{Code: code, Message: truncateRunesTo(msg, intakeMaxWarningMessage), Facts: idx})
	}
	if rejected > 0 {
		out.DroppedCount += rejected
		if len(out.Dropped) < intakeMaxDroppedEntries {
			out.Dropped = append(out.Dropped, ProductIntakeDropped{Reason: "invalid_from_runtime", Count: rejected})
		}
	}
	return out
}

// Commit approves the ticked facts as claims. The owner may edit any text, so nothing is re-checked against the source.
// A text the AI may never say (phone, link, profanity, a 100% discount) is refused (400 CLAIM_TEXT_NOT_ALLOWED). A fact needs
// confirmed_risk when the Studio marks it with a risk flag (400 INTAKE_RISK_NOT_CONFIRMED, as before) and ALSO when the server
// itself finds health/absolute wording in it, whatever flags the client sent (409 CLAIM_RISK_CONFIRMATION_REQUIRED).
// A price in a created claim that differs from the product's price comes back as a warning, never a refusal.
func (s *ProductIntakeService) Commit(ctx context.Context, tenantID, productID, actorID string, facts []domain.IntakeCommitFact) (*domain.IntakeCommitResult, error) {
	if !validProductID(productID) {
		return nil, intakeErr(http.StatusNotFound, "PRODUCT_NOT_FOUND", "Không tìm thấy sản phẩm.")
	}
	if len(facts) < 1 || len(facts) > domain.IntakeMaxCommitFacts {
		return nil, intakeErr(http.StatusBadRequest, "INTAKE_INVALID", fmt.Sprintf("Cần từ 1 đến %d thông tin.", domain.IntakeMaxCommitFacts))
	}
	clean := make([]domain.IntakeCommitFact, 0, len(facts))
	var unconfirmed, riskIndexes []int
	var phrases []string
	seenPhrase := map[string]bool{}
	for i, f := range facts {
		text, ok := claimText(f.Text, domain.IntakeMinClaimRunes, domain.IntakeMaxClaimRunes)
		if !ok || !domain.IntakeClaimTypes[f.Type] || !intakeOrigins[f.Origin] || len(f.Flags) > domain.IntakeMaxFlagsPerFact {
			return nil, intakeErr(http.StatusBadRequest, "INTAKE_INVALID", fmt.Sprintf("Thông tin số %d không hợp lệ (loại, độ dài 5-500 ký tự).", i+1))
		}
		flags, risky := normalizeFlags(f.Flags)
		if flags == nil {
			return nil, intakeErr(http.StatusBadRequest, "INTAKE_INVALID", fmt.Sprintf("Thông tin số %d có nhãn không hợp lệ.", i+1))
		}
		if msg := claimsafety.Refusal(text); msg != "" {
			e := intakeErr(http.StatusBadRequest, "CLAIM_TEXT_NOT_ALLOWED", fmt.Sprintf("Thông tin số %d: %s", i+1, msg))
			e.Indexes = []int{i}
			return nil, e
		}
		if risky && !f.ConfirmedRisk {
			unconfirmed = append(unconfirmed, i)
		}
		if found := claimsafety.RiskyPhrases(text); len(found) > 0 && !f.ConfirmedRisk {
			riskIndexes = append(riskIndexes, i)
			for _, phrase := range found {
				if key := strings.ToLower(phrase); !seenPhrase[key] {
					seenPhrase[key] = true
					phrases = append(phrases, phrase)
				}
			}
		}
		clean = append(clean, domain.IntakeCommitFact{Type: f.Type, Text: text, Origin: f.Origin, Flags: flags, ConfirmedRisk: f.ConfirmedRisk})
	}
	if len(unconfirmed) > 0 {
		e := intakeErr(http.StatusBadRequest, "INTAKE_RISK_NOT_CONFIRMED", "Các thông tin rủi ro cần được xác nhận riêng trước khi duyệt.")
		e.Indexes = unconfirmed
		return nil, e
	}
	if len(riskIndexes) > 0 {
		e := intakeErr(http.StatusConflict, "CLAIM_RISK_CONFIRMATION_REQUIRED", claimsafety.RiskMessage(phrases))
		e.Indexes, e.Phrases = riskIndexes, phrases
		return nil, e
	}
	out, err := s.repo.CommitIntakeClaims(ctx, tenantID, productID, actorID, clean)
	switch {
	case errors.Is(err, domain.ErrIntakeProductNotFound):
		return nil, intakeErr(http.StatusNotFound, "PRODUCT_NOT_FOUND", "Không tìm thấy sản phẩm.")
	case errors.Is(err, domain.ErrIntakeProductInUse):
		return nil, intakeErr(http.StatusConflict, "PRODUCT_IN_USE", "Sản phẩm đang được dùng trong một phiên đang chuẩn bị hoặc đang phát nên chưa sửa được.")
	case errors.Is(err, domain.ErrIntakeBusy):
		return nil, intakeErr(http.StatusConflict, "INTAKE_BUSY_TRY_AGAIN", "Hệ thống đang bận, thử lại.")
	case errors.Is(err, domain.ErrIntakeTooManyClaims):
		return nil, intakeErr(http.StatusConflict, "INTAKE_TOO_MANY_CLAIMS", fmt.Sprintf("Mỗi sản phẩm tối đa %d thông tin.", domain.IntakeMaxClaimsPerProd))
	case err != nil:
		return nil, fmt.Errorf("commit intake claims: %w", err)
	}
	out.Warnings = []string{}
	for _, c := range out.Created {
		if w := claimsafety.PriceWarning(c.Text, out.PriceVND); w != "" {
			out.Warnings = append(out.Warnings, w)
		}
	}
	return out, nil
}

// normalizeFlags returns the sorted, de-duplicated flags and whether any is a risk flag; nil flags = a malformed name.
func normalizeFlags(in []string) ([]string, bool) {
	seen := map[string]bool{}
	out := []string{}
	risky := false
	for _, flag := range in {
		flag = strings.TrimSpace(flag)
		if !intakeFlagPattern.MatchString(flag) {
			return nil, false
		}
		if seen[flag] {
			continue
		}
		seen[flag] = true
		out = append(out, flag)
		risky = risky || domain.IntakeRiskFlags[flag]
	}
	sort.Strings(out)
	return out, risky
}
