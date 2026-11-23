package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

const (
	intakeTenant  = "11111111-1111-4111-8111-111111111111"
	intakeProduct = "33333333-3333-4333-8333-333333333333"
	// secretMarker is merchant text that must never reach a log line.
	secretMarker = "SECRET-MERCHANT-TEXT-0451"
)

type fakeIntakeRepo struct {
	exists   bool
	product  domain.IntakeProduct
	commitIn []domain.IntakeCommitFact
	result   *domain.IntakeCommitResult
	err      error
	existErr error
}

func (r *fakeIntakeRepo) IntakeProduct(context.Context, string, string) (*domain.IntakeProduct, error) {
	if !r.exists || r.existErr != nil {
		return nil, r.existErr
	}
	p := r.product
	return &p, nil
}

func (r *fakeIntakeRepo) CommitIntakeClaims(_ context.Context, _, _, _ string, facts []domain.IntakeCommitFact) (*domain.IntakeCommitResult, error) {
	r.commitIn = facts
	if r.err != nil {
		return nil, r.err
	}
	if r.result != nil {
		return r.result, nil
	}
	out := &domain.IntakeCommitResult{Created: []domain.IntakeCreatedClaim{}}
	for i, f := range facts {
		out.Created = append(out.Created, domain.IntakeCreatedClaim{ID: fmt.Sprintf("claim-%d", i), Type: f.Type, Text: f.Text})
	}
	return out, nil
}

type fakeExtractor struct {
	out     *ProductIntakeExtractResult
	err     error
	calls   int
	text    string
	product domain.IntakeProduct
}

func (e *fakeExtractor) ExtractProductIntake(_ context.Context, text string, product domain.IntakeProduct) (*ProductIntakeExtractResult, error) {
	e.calls++
	e.text, e.product = text, product
	return e.out, e.err
}

func newIntakeService(repo *fakeIntakeRepo, ex *fakeExtractor) (*ProductIntakeService, *bytes.Buffer) {
	var logs bytes.Buffer
	return NewProductIntakeService(repo, ex, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))), &logs
}

func intakeCode(t *testing.T, err error) (int, string) {
	t.Helper()
	var ie *ProductIntakeError
	if !errors.As(err, &ie) {
		t.Fatalf("want a ProductIntakeError, got %v", err)
	}
	return ie.Status, ie.Code
}

func sampleResult() *ProductIntakeExtractResult {
	return &ProductIntakeExtractResult{
		Facts: []ProductIntakeFact{
			{Type: "feature", Text: "Vải cotton thoáng mát", Evidence: "vải cotton", Flags: []string{}},
			{Type: "warranty", Text: "Bảo hành 12 tháng", Evidence: "bảo hành 12 tháng", Flags: []string{"guarantee"}},
		},
		DroppedCount: 2, Dropped: []ProductIntakeDropped{{Reason: "evidence_missing", Count: 2}},
	}
}

func TestExtractReturnsIndexedFactsAndDroppedCounts(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{out: sampleResult()})
	out, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton, bảo hành 12 tháng")
	if err != nil || len(out.Facts) != 2 || out.Facts[0].Index != 0 || out.Facts[1].Index != 1 || out.DroppedCount != 2 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestExtractKeepsRiskFlagsFromTheRuntime(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{out: sampleResult()})
	out, _ := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	if len(out.Facts[1].Flags) != 1 || out.Facts[1].Flags[0] != "guarantee" {
		t.Fatalf("flags lost: %+v", out.Facts[1])
	}
}

func TestExtractDropsRuntimeFactsWithUnknownTypeAndCountsThem(t *testing.T) {
	bad := &ProductIntakeExtractResult{Facts: []ProductIntakeFact{{Type: "made_up", Text: "Một thông tin đủ dài", Flags: []string{}}}}
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{out: bad})
	out, _ := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	if len(out.Facts) != 0 || out.DroppedCount != 1 {
		t.Fatalf("out=%+v", out)
	}
}

func TestExtractUnknownProductIs404AndSkipsTheRuntime(t *testing.T) {
	ex := &fakeExtractor{out: sampleResult()}
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: false}, ex)
	_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	status, code := intakeCode(t, err)
	if status != http.StatusNotFound || code != "PRODUCT_NOT_FOUND" || ex.calls != 0 {
		t.Fatalf("status=%d code=%s calls=%d", status, code, ex.calls)
	}
}

func TestExtractMalformedProductIDIs404WithoutTouchingTheRepo(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{existErr: errors.New("must not be called")}, &fakeExtractor{})
	_, err := svc.Extract(context.Background(), intakeTenant, "not-a-uuid", "Áo cotton")
	if status, _ := intakeCode(t, err); status != http.StatusNotFound {
		t.Fatalf("status=%d", status)
	}
}

func TestExtractEmptyTextIs400(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
	_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "   \n ")
	if status, code := intakeCode(t, err); status != http.StatusBadRequest || code != "INTAKE_INVALID" {
		t.Fatalf("status=%d code=%s", status, code)
	}
}

func TestExtractTooManyRunesIs413(t *testing.T) {
	ex := &fakeExtractor{}
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, ex)
	_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, strings.Repeat("a", domain.IntakeMaxExtractRunes+1))
	if status, code := intakeCode(t, err); status != http.StatusRequestEntityTooLarge || code != "INTAKE_TOO_LARGE" || ex.calls != 0 {
		t.Fatalf("status=%d code=%s calls=%d", status, code, ex.calls)
	}
}

func TestExtractTooManyBytesIs413BeforeCallingTheRuntime(t *testing.T) {
	ex := &fakeExtractor{}
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, ex)
	// 15 000 characters of 4 bytes each: under the rune limit, over the 60 000-byte cap.
	_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, strings.Repeat("😀", 15001))
	if status, code := intakeCode(t, err); status != http.StatusRequestEntityTooLarge || code != "INTAKE_TOO_LARGE" || ex.calls != 0 {
		t.Fatalf("status=%d code=%s calls=%d", status, code, ex.calls)
	}
}

func TestExtractRateLimitsTheEleventhCallInAnHour(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{out: sampleResult()})
	for i := 0; i < intakeRateLimit; i++ {
		if _, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton"); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	var ie *ProductIntakeError
	if !errors.As(err, &ie) || ie.Status != http.StatusTooManyRequests || ie.Code != "INTAKE_RATE_LIMITED" || ie.RetryAfter <= 0 {
		t.Fatalf("want 429 with Retry-After, got %+v (%v)", ie, err)
	}
}

func TestExtractRateLimitIsPerWorkspace(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{out: sampleResult()})
	for i := 0; i < intakeRateLimit; i++ {
		_, _ = svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	}
	if _, err := svc.Extract(context.Background(), "44444444-4444-4444-8444-444444444444", intakeProduct, "Áo cotton"); err != nil {
		t.Fatalf("another workspace must not be limited: %v", err)
	}
}

func TestIntakeLimiterFreesASlotWhenTheOldestUseLeavesTheWindow(t *testing.T) {
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	l := newIntakeLimiter(2, time.Hour, func() time.Time { return now })
	l.take("w")
	now = now.Add(10 * time.Minute)
	l.take("w")
	if ok, wait := l.take("w"); ok || wait != 50*time.Minute {
		t.Fatalf("third use in the window must wait 50m, got ok=%v wait=%v", ok, wait)
	}
	now = now.Add(51 * time.Minute)
	if ok, _ := l.take("w"); !ok {
		t.Fatal("a slot must be free once the oldest use is older than the window")
	}
}

func TestExtractMapsRuntimeFailures(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"bad request", &AIRuntimeHTTPError{StatusCode: 400, Detail: "x"}, 400, "INTAKE_INVALID"},
		{"any 413 shape", &AIRuntimeHTTPError{StatusCode: 413, Detail: `{"unexpected":"shape"}`}, 413, "INTAKE_TOO_LARGE"},
		{"llm failed", &AIRuntimeHTTPError{StatusCode: 502, Detail: "INTAKE_LLM_FAILED"}, 502, "INTAKE_LLM_FAILED"},
		{"feature off in runtime", &AIRuntimeHTTPError{StatusCode: 503, Detail: "INTAKE_DISABLED"}, 503, "INTAKE_UNAVAILABLE"},
		{"runtime busy", &AIRuntimeHTTPError{StatusCode: 503, Detail: `{"error":{"code":"INTAKE_BUSY"}}`}, 503, "INTAKE_BUSY"},
		{"wrong internal token", &AIRuntimeHTTPError{StatusCode: 403, Detail: "forbidden"}, 503, "INTAKE_UNAVAILABLE"},
		{"runtime unreachable", fmt.Errorf("%w: down", domain.ErrAIRuntimeUnavailable), 503, "INTAKE_UNAVAILABLE"},
		{"timeout", context.DeadlineExceeded, 502, "INTAKE_LLM_FAILED"},
		{"unparsable answer", errors.New("parse ai runtime response: bad json"), 502, "INTAKE_LLM_FAILED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{err: tc.err})
			_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
			if status, code := intakeCode(t, err); status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("got %d %s, want %d %s", status, code, tc.wantStatus, tc.wantCode)
			}
		})
	}
}

func TestExtractNeverLogsMerchantTextOrRuntimeBody(t *testing.T) {
	failing := &AIRuntimeHTTPError{StatusCode: 502, Detail: "echo " + secretMarker}
	for _, ex := range []*fakeExtractor{{out: sampleResult()}, {err: failing}, {err: fmt.Errorf("%w: %s", domain.ErrAIRuntimeUnavailable, secretMarker)}} {
		svc, logs := newIntakeService(&fakeIntakeRepo{exists: true}, ex)
		_, _ = svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo "+secretMarker)
		if strings.Contains(logs.String(), secretMarker) || strings.Contains(logs.String(), "Vải cotton") {
			t.Fatalf("merchant text or facts leaked into the log: %s", logs.String())
		}
	}
}

func TestExtractErrorsNeverCarryTheRuntimeBody(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{err: &AIRuntimeHTTPError{StatusCode: 502, Detail: secretMarker}})
	_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	var ie *ProductIntakeError
	if !errors.As(err, &ie) || strings.Contains(ie.Message, secretMarker) || strings.Contains(err.Error(), secretMarker) {
		t.Fatalf("the answer must not echo the Runtime body: %+v", ie)
	}
}

func commitFact(text string) domain.IntakeCommitFact {
	return domain.IntakeCommitFact{Type: "feature", Text: text, Origin: "extracted", Flags: []string{}}
}

func TestCommitCreatesApprovedClaimsViaTheRepository(t *testing.T) {
	repo := &fakeIntakeRepo{exists: true}
	svc, _ := newIntakeService(repo, &fakeExtractor{})
	out, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "user-1", []domain.IntakeCommitFact{commitFact("Vải cotton thoáng mát"), commitFact("Giao toàn quốc")})
	if err != nil || len(out.Created) != 2 || len(repo.commitIn) != 2 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestCommitTrimsTextBeforeStoring(t *testing.T) {
	repo := &fakeIntakeRepo{exists: true}
	svc, _ := newIntakeService(repo, &fakeExtractor{})
	_, _ = svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("   Vải cotton thoáng mát  ")})
	if repo.commitIn[0].Text != "Vải cotton thoáng mát" {
		t.Fatalf("stored %q", repo.commitIn[0].Text)
	}
}

func TestCommitRiskFlagWithoutConfirmationIs400WithIndexes(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
	risky := commitFact("Chứng nhận ISO 9001")
	risky.Flags = []string{"certification"}
	_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("Vải cotton thoáng mát"), risky, risky})
	var ie *ProductIntakeError
	if !errors.As(err, &ie) || ie.Code != "INTAKE_RISK_NOT_CONFIRMED" || ie.Status != 400 || len(ie.Indexes) != 2 || ie.Indexes[0] != 1 || ie.Indexes[1] != 2 {
		t.Fatalf("got %+v", ie)
	}
}

func TestCommitRiskFlagWithConfirmationIsStoredWithItsEvidenceFlags(t *testing.T) {
	repo := &fakeIntakeRepo{exists: true}
	svc, _ := newIntakeService(repo, &fakeExtractor{})
	risky := commitFact("Bảo hành 12 tháng")
	risky.Type, risky.Flags, risky.ConfirmedRisk = "warranty", []string{"guarantee", "discount", "guarantee"}, true
	if _, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{risky}); err != nil {
		t.Fatal(err)
	}
	got := repo.commitIn[0]
	if !got.ConfirmedRisk || strings.Join(got.Flags, ",") != "discount,guarantee" {
		t.Fatalf("flags must be sorted and unique and the confirmation kept: %+v", got)
	}
}

func TestCommitHealthFlagNeedsConfirmationLikeTheRuntimeNameIt(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
	f := commitFact("Hỗ trợ giảm cân tự nhiên")
	f.Flags = []string{"health"}
	_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{f})
	if _, code := intakeCode(t, err); code != "INTAKE_RISK_NOT_CONFIRMED" {
		t.Fatalf("code=%s", code)
	}
}

func TestCommitSoftFlagsDoNotNeedConfirmation(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
	f := commitFact("Thương hiệu Livento")
	f.Flags = []string{"unknown_proper_name", "edited"}
	if _, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{f}); err != nil {
		t.Fatalf("soft flags must pass: %v", err)
	}
}

func TestCommitRejectsInvalidFacts(t *testing.T) {
	long := strings.Repeat("a", domain.IntakeMaxClaimRunes+1)
	cases := map[string]domain.IntakeCommitFact{
		"unknown type":   {Type: "nope", Text: "Một thông tin đủ dài", Origin: "extracted"},
		"too short":      {Type: "feature", Text: "Ngắn", Origin: "extracted"},
		"too long":       {Type: "feature", Text: long, Origin: "extracted"},
		"nul byte":       {Type: "feature", Text: "Thông tin\x00 có byte NUL", Origin: "extracted"},
		"unknown origin": {Type: "feature", Text: "Một thông tin đủ dài", Origin: "robot"},
		"bad flag name":  {Type: "feature", Text: "Một thông tin đủ dài", Origin: "manual", Flags: []string{"Bad Flag!"}},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
			_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{f})
			if status, code := intakeCode(t, err); status != 400 || code != "INTAKE_INVALID" {
				t.Fatalf("got %d %s", status, code)
			}
		})
	}
}

func TestCommitNeedsBetweenOneAndFortyFacts(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
	many := make([]domain.IntakeCommitFact, domain.IntakeMaxCommitFacts+1)
	for i := range many {
		many[i] = commitFact(fmt.Sprintf("Thông tin số %d của sản phẩm", i))
	}
	for _, in := range [][]domain.IntakeCommitFact{nil, many} {
		_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", in)
		if status, code := intakeCode(t, err); status != 400 || code != "INTAKE_INVALID" {
			t.Fatalf("got %d %s for %d facts", status, code, len(in))
		}
	}
}

func TestCommitMapsRepositoryOutcomes(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"product missing or other workspace", domain.ErrIntakeProductNotFound, 404, "PRODUCT_NOT_FOUND"},
		{"frozen by a running session", domain.ErrIntakeProductInUse, 409, "PRODUCT_IN_USE"},
		{"over the claim cap", domain.ErrIntakeTooManyClaims, 409, "INTAKE_TOO_MANY_CLAIMS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newIntakeService(&fakeIntakeRepo{exists: true, err: tc.err}, &fakeExtractor{})
			_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("Một thông tin đủ dài")})
			if status, code := intakeCode(t, err); status != tc.wantStatus || code != tc.wantCode {
				t.Fatalf("got %d %s", status, code)
			}
		})
	}
}

func TestCommitUnexpectedRepositoryErrorIsNotAProductIntakeError(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true, err: errors.New("db down")}, &fakeExtractor{})
	_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("Một thông tin đủ dài")})
	var ie *ProductIntakeError
	if err == nil || errors.As(err, &ie) {
		t.Fatalf("an internal failure must stay opaque, got %v", err)
	}
}

func TestCommitMalformedProductIDIs404(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
	_, err := svc.Commit(context.Background(), intakeTenant, "x", "u", []domain.IntakeCommitFact{commitFact("Một thông tin đủ dài")})
	if status, _ := intakeCode(t, err); status != 404 {
		t.Fatalf("status=%d", status)
	}
}

func TestExtractSendsTheProductNameAndPrice(t *testing.T) {
	price := int64(199000)
	ex := &fakeExtractor{out: sampleResult()}
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true, product: domain.IntakeProduct{Name: "Áo thun", PriceVND: &price}}, ex)
	if _, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton"); err != nil {
		t.Fatal(err)
	}
	if ex.product.Name != "Áo thun" || ex.product.PriceVND == nil || *ex.product.PriceVND != 199000 {
		t.Fatalf("product context = %+v", ex.product)
	}
}

func TestCommitRefusesTextTheAIMayNeverSay(t *testing.T) {
	contact := "Không ghi số điện thoại hoặc đường link vào thông tin cho người dẫn AI."
	cases := []struct{ text, msg string }{
		{"Liên hệ 0912345678", contact},
		{"Xem thêm ở www.example.com", contact},
		{"Hàng đéo tốt đâu", "Thông tin có từ ngữ không phù hợp."},
		{"shit", "Thông tin có từ ngữ không phù hợp."},
		{"Giảm 100% cho khách hôm nay", "Mức giảm phải dưới 100%."},
	}
	for _, c := range cases {
		text, msg := c.text, c.msg
		repo := &fakeIntakeRepo{exists: true}
		svc, _ := newIntakeService(repo, &fakeExtractor{})
		f := commitFact(text)
		f.ConfirmedRisk = true
		_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("Vải cotton thoáng mát"), f})
		var ie *ProductIntakeError
		if !errors.As(err, &ie) || ie.Status != 400 || ie.Code != "CLAIM_TEXT_NOT_ALLOWED" || ie.Message != msg ||
			len(ie.Indexes) != 1 || ie.Indexes[0] != 1 || repo.commitIn != nil {
			t.Errorf("%q: %+v", text, ie)
		}
	}
}

func TestCommitRecomputesRiskWhateverFlagsTheClientSent(t *testing.T) {
	repo := &fakeIntakeRepo{exists: true}
	svc, _ := newIntakeService(repo, &fakeExtractor{})
	health := commitFact("Giúp điều trị mụn")
	health.Flags = []string{"health"}
	absolute := commitFact("Cam kết chính hãng")
	_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("Vải cotton thoáng mát"), health, absolute})
	var ie *ProductIntakeError
	if !errors.As(err, &ie) || ie.Status != 409 || ie.Code != "CLAIM_RISK_CONFIRMATION_REQUIRED" || len(ie.Indexes) != 2 || ie.Indexes[0] != 1 || ie.Indexes[1] != 2 ||
		strings.Join(ie.Phrases, "|") != "điều trị|Cam kết" || repo.commitIn != nil {
		t.Fatalf("got %+v", ie)
	}
	health.ConfirmedRisk, absolute.ConfirmedRisk = true, true
	if _, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{health, absolute}); err != nil {
		t.Fatalf("confirmed: %v", err)
	}
}

func TestCommitOtherProductFlagNeedsConfirmation(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
	f := commitFact("Quần jean ống rộng")
	f.Flags = []string{"other_product"}
	_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{f})
	if _, code := intakeCode(t, err); code != "INTAKE_RISK_NOT_CONFIRMED" {
		t.Fatalf("code=%s", code)
	}
	f.ConfirmedRisk = true
	if _, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{f}); err != nil {
		t.Fatal(err)
	}
}

func TestCommitCleansMarkupAndEmoji(t *testing.T) {
	repo := &fakeIntakeRepo{exists: true}
	svc, _ := newIntakeService(repo, &fakeExtractor{})
	if _, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("<b>Vải</b> cotton 😍 thoáng mát")}); err != nil {
		t.Fatal(err)
	}
	if repo.commitIn[0].Text != "Vải cotton thoáng mát" {
		t.Fatalf("stored %q", repo.commitIn[0].Text)
	}
}

func TestCommitWarnsWhenAClaimPriceDiffersFromTheProductPrice(t *testing.T) {
	price := int64(199000)
	repo := &fakeIntakeRepo{exists: true, result: &domain.IntakeCommitResult{PriceVND: &price, Created: []domain.IntakeCreatedClaim{
		{ID: "a", Type: "promotion", Text: "Giá chỉ 150k hôm nay"},
		{ID: "b", Type: "promotion", Text: "Từ 250k còn 199k"},
		{ID: "c", Type: "feature", Text: "Vải cotton thoáng mát"},
	}}}
	svc, _ := newIntakeService(repo, &fakeExtractor{})
	out, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("Giá chỉ 150k hôm nay")})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Warnings) != 2 || out.Warnings[0] != "Giá trong ý «Giá chỉ 150k hôm nay» khác giá bán đã nhập (199.000 đ)." ||
		out.Warnings[1] != "Giá trong ý «Từ 250k còn 199k» khác giá bán đã nhập (199.000 đ)." {
		t.Fatalf("warnings = %q, %v", out.Warnings, err)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "PriceVND") || strings.Contains(string(b), "price_vnd") {
		t.Fatalf("the price must not be returned: %s", b)
	}
}
