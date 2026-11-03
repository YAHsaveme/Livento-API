package usecase

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

var _ net.Error = timeoutErr{}

func TestIntakeExtractTimeoutFitsInsideTheRequestBudget(t *testing.T) {
	if intakeExtractTimeout >= 60*time.Second {
		t.Fatalf("the Runtime wait (%v) must stay below the 60 s write timeout and nginx proxy_read_timeout", intakeExtractTimeout)
	}
}

func TestExtractNetworkTimeoutIs502LLMFailed(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{err: timeoutErr{}})
	_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	if status, code := intakeCode(t, err); status != http.StatusBadGateway || code != "INTAKE_LLM_FAILED" {
		t.Fatalf("got %d %s", status, code)
	}
}

func TestExtractRuntimeFailureGivesTheRateSlotBack(t *testing.T) {
	ex := &fakeExtractor{err: &AIRuntimeHTTPError{StatusCode: 502, Detail: "x"}}
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, ex)
	for i := 0; i < intakeRateLimit+5; i++ {
		_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
		if _, code := intakeCode(t, err); code == "INTAKE_RATE_LIMITED" {
			t.Fatalf("a failed extraction must not spend a slot (call %d)", i+1)
		}
	}
}

func TestExtractSuccessSpendsTheRateSlot(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{out: sampleResult()})
	for i := 0; i < intakeRateLimit; i++ {
		_, _ = svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	}
	_, err := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	if _, code := intakeCode(t, err); code != "INTAKE_RATE_LIMITED" {
		t.Fatalf("code=%s", code)
	}
}

func TestIntakeLimiterRefundFreesTheLastSlot(t *testing.T) {
	l := newIntakeLimiter(1, time.Hour, time.Now)
	l.take("w")
	l.refund("w")
	if ok, _ := l.take("w"); !ok {
		t.Fatal("a refunded slot must be usable again")
	}
}

func TestIntakeLimiterRefundOnAnEmptyKeyIsHarmless(t *testing.T) {
	l := newIntakeLimiter(1, time.Hour, time.Now)
	l.refund("never-used")
	if ok, _ := l.take("never-used"); !ok {
		t.Fatal("refunding an unused key must not break the limiter")
	}
}

func TestExtractCapsEvidenceAtOneThousandRunes(t *testing.T) {
	big := &ProductIntakeExtractResult{Facts: []ProductIntakeFact{{Type: "feature", Text: "Vải cotton thoáng mát", Evidence: strings.Repeat("ê", 5000), Flags: []string{}}}}
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{out: big})
	out, _ := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	if got := len([]rune(out.Facts[0].Evidence)); got != intakeMaxEvidenceRunes {
		t.Fatalf("evidence has %d runes", got)
	}
}

func TestExtractCapsDroppedEntriesAndReasonLength(t *testing.T) {
	in := &ProductIntakeExtractResult{}
	for i := 0; i < 50; i++ {
		in.Dropped = append(in.Dropped, ProductIntakeDropped{Reason: strings.Repeat("r", 200), Count: 1})
	}
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{out: in})
	out, _ := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	if len(out.Dropped) != intakeMaxDroppedEntries || len(out.Dropped[0].Reason) != intakeMaxDroppedReasonLn {
		t.Fatalf("entries=%d reason=%d", len(out.Dropped), len(out.Dropped[0].Reason))
	}
}

func TestExtractCleansRuntimeFactTextOfNewlines(t *testing.T) {
	in := &ProductIntakeExtractResult{Facts: []ProductIntakeFact{{Type: "feature", Text: "Vải cotton\nthoáng   mát", Flags: []string{}}}}
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{out: in})
	out, _ := svc.Extract(context.Background(), intakeTenant, intakeProduct, "Áo cotton")
	if out.Facts[0].Text != "Vải cotton thoáng mát" {
		t.Fatalf("text=%q", out.Facts[0].Text)
	}
}

func TestCommitCollapsesWhitespaceAndControlSpacesBeforeStoring(t *testing.T) {
	repo := &fakeIntakeRepo{exists: true}
	svc, _ := newIntakeService(repo, &fakeExtractor{})
	raw := "  Vải\tcotton\r\n thoáng  mát  "
	if _, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact(raw)}); err != nil {
		t.Fatal(err)
	}
	if repo.commitIn[0].Text != "Vải cotton thoáng mát" {
		t.Fatalf("stored %q", repo.commitIn[0].Text)
	}
}

func TestCommitRejectsControlCharacters(t *testing.T) {
	for _, bad := range []string{"Vải cotton\x00thoáng mát", "Vải cotton\x1bthoáng mát", "Vải cotton\u0090thoáng mát", "Vải cotton\x7fthoáng mát", "Vải cotton \xff thoáng"} {
		svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
		_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact(bad)})
		if status, code := intakeCode(t, err); status != 400 || code != "INTAKE_INVALID" {
			t.Fatalf("%q: got %d %s", bad, status, code)
		}
	}
}

func TestCommitLengthIsCountedAfterCollapsingWhitespace(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true}, &fakeExtractor{})
	// 2 letters + a lot of whitespace: "a b" is 3 runes after cleaning, below the 5-rune minimum.
	_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("a  \n\n  b")})
	if status, _ := intakeCode(t, err); status != 400 {
		t.Fatalf("status=%d", status)
	}
}

func TestCommitBusyProductIs409TryAgain(t *testing.T) {
	svc, _ := newIntakeService(&fakeIntakeRepo{exists: true, err: domain.ErrIntakeBusy}, &fakeExtractor{})
	_, err := svc.Commit(context.Background(), intakeTenant, intakeProduct, "u", []domain.IntakeCommitFact{commitFact("Một thông tin đủ dài")})
	if status, code := intakeCode(t, err); status != http.StatusConflict || code != "INTAKE_BUSY_TRY_AGAIN" {
		t.Fatalf("got %d %s", status, code)
	}
}

func TestExtractTimeoutHelperRecognisesNetAndContextTimeouts(t *testing.T) {
	if !isTimeout(timeoutErr{}) || !isTimeout(context.DeadlineExceeded) || isTimeout(errors.New("boom")) {
		t.Fatal("isTimeout must recognise net timeouts and deadline errors only")
	}
}
