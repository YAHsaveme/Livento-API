package domain

import (
	"errors"
	"fmt"
	"testing"
)

func fact(text string) IntakeCommitFact {
	return IntakeCommitFact{Type: "feature", Text: text, Origin: "extracted", Flags: []string{}}
}

func TestIntakeKeyIgnoresCaseSpacingAndTrailingPunctuation(t *testing.T) {
	if IntakeKey("  Áo   COTTON mặc mát. ") != IntakeKey("áo cotton mặc mát") {
		t.Fatal("same claim in different case, spacing and punctuation must share a key")
	}
}

func TestIntakeKeyNormalisesUnicodeForm(t *testing.T) {
	decomposed := "Các" // "Các" with a combining accent
	if IntakeKey(decomposed) != IntakeKey("Các") {
		t.Fatal("NFD and NFC spellings must share a key")
	}
}

func TestPlanIntakeCommitSkipsTextAlreadyOnTheProduct(t *testing.T) {
	fresh, skipped, err := PlanIntakeCommit([]string{"Vải cotton 100%"}, []IntakeCommitFact{fact("vải cotton 100%."), fact("Giao toàn quốc")})
	if err != nil || skipped != 1 || len(fresh) != 1 || fresh[0].Text != "Giao toàn quốc" {
		t.Fatalf("fresh=%v skipped=%d err=%v", fresh, skipped, err)
	}
}

func TestPlanIntakeCommitSkipsRepeatsInsideTheBatch(t *testing.T) {
	fresh, skipped, err := PlanIntakeCommit(nil, []IntakeCommitFact{fact("Giao nhanh trong ngày"), fact("giao nhanh trong ngày")})
	if err != nil || skipped != 1 || len(fresh) != 1 {
		t.Fatalf("fresh=%v skipped=%d err=%v", fresh, skipped, err)
	}
}

func existingClaims(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("Thông tin hiện có số %d", i)
	}
	return out
}

func TestPlanIntakeCommitAllowsExactlyFortyClaims(t *testing.T) {
	fresh, _, err := PlanIntakeCommit(existingClaims(39), []IntakeCommitFact{fact("Thông tin mới thứ bốn mươi")})
	if err != nil || len(fresh) != 1 {
		t.Fatalf("the 40th claim must be accepted: %v %v", fresh, err)
	}
}

func TestPlanIntakeCommitRefusesTheFortyFirstClaim(t *testing.T) {
	_, _, err := PlanIntakeCommit(existingClaims(40), []IntakeCommitFact{fact("Thông tin mới thứ bốn mươi mốt")})
	if !errors.Is(err, ErrIntakeTooManyClaims) {
		t.Fatalf("want ErrIntakeTooManyClaims, got %v", err)
	}
}

func TestPlanIntakeCommitDuplicatesDoNotCountTowardsTheCap(t *testing.T) {
	_, skipped, err := PlanIntakeCommit(existingClaims(40), []IntakeCommitFact{fact("thông tin hiện có số 3")})
	if err != nil || skipped != 1 {
		t.Fatalf("a duplicate at the cap is skipped, not refused: skipped=%d err=%v", skipped, err)
	}
}

func TestPlanIntakeCommitAcceptsAnAllDuplicatesCommitOnAProductAlreadyOverTheCap(t *testing.T) {
	fresh, skipped, err := PlanIntakeCommit(existingClaims(45), []IntakeCommitFact{fact("thông tin hiện có số 3")})
	if err != nil || len(fresh) != 0 || skipped != 1 {
		t.Fatalf("a product already over 40 from another path must still accept duplicates only: fresh=%v skipped=%d err=%v", fresh, skipped, err)
	}
}

func TestPlanIntakeCommitStillRefusesNewClaimsOnAProductOverTheCap(t *testing.T) {
	_, _, err := PlanIntakeCommit(existingClaims(45), []IntakeCommitFact{fact("Một thông tin hoàn toàn mới")})
	if !errors.Is(err, ErrIntakeTooManyClaims) {
		t.Fatalf("want ErrIntakeTooManyClaims, got %v", err)
	}
}

func TestCleanClaimTextCollapsesEveryKindOfWhitespaceRun(t *testing.T) {
	got, ok := CleanClaimText("  Vải\tcotton\r\n  thoáng   mát \n")
	if !ok || got != "Vải cotton thoáng mát" {
		t.Fatalf("got %q ok=%v", got, ok)
	}
}

func TestCleanClaimTextNormalisesToNFC(t *testing.T) {
	got, _ := CleanClaimText("Các loại")
	if got != "Các loại" {
		t.Fatalf("got %q", got)
	}
}

func TestCleanClaimTextRefusesAnyRemainingControlCharacter(t *testing.T) {
	for _, bad := range []string{"a\x00b", "a\x1bb", "a\x7fb", "a\u0085b\u0090c", "a\u009fb"} {
		if _, ok := CleanClaimText(bad); ok {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

func TestCleanClaimTextRefusesInvalidUTF8(t *testing.T) {
	if _, ok := CleanClaimText("Vải \xff cotton"); ok {
		t.Fatal("invalid UTF-8 must be refused")
	}
}

func TestRiskFlagsMatchTheRuntimeExtractorNames(t *testing.T) {
	for _, name := range []string{"health", "certification", "guarantee", "superlative", "discount", "time_limited"} {
		if !IntakeRiskFlags[name] {
			t.Fatalf("%s must be a risk flag", name)
		}
	}
}

func TestSoftFlagsAreNotRiskFlags(t *testing.T) {
	if IntakeRiskFlags["unknown_proper_name"] || IntakeRiskFlags["edited"] {
		t.Fatal("unknown_proper_name and edited are informational only")
	}
}
