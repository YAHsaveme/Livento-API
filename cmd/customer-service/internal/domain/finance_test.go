package domain

import (
	"testing"
	"time"
)

func TestParseBankLocalTimeIsVietnamTimeOrNothing(t *testing.T) {
	got := ParseBankLocalTime(" 2026-11-06 00:30:00 ")
	if got == nil || !got.Equal(time.Date(2026, 11, 5, 17, 30, 0, 0, time.UTC)) {
		t.Fatalf("00:30 in Vietnam is 17:30 UTC the previous day: %v", got)
	}
	for _, bad := range []string{"", "2026-11-06T00:30:00Z", "06/11/2026 00:30:00", "2026-02-30 10:00:00", "2026-11-06"} {
		if ParseBankLocalTime(bad) != nil {
			t.Fatalf("%q is not a usable bank time", bad)
		}
	}
}

func TestAccountsAreComparedNormalizedAndStoredAsLastFour(t *testing.T) {
	if NormalizeAccount(" 0123-4567 89 ") != "0123456789" || NormalizeAccount("vqr-ab12") != "VQRAB12" {
		t.Fatal("formatting never decides a match")
	}
	if AccountLast4("0123-4567-89") != "6789" || AccountLast4("12") != "12" || AccountLast4("") != "" {
		t.Fatal("only the last four characters are kept")
	}
	approved := map[string]bool{"0123456789": true}
	cases := map[string]string{"0123 456 789": BeneficiaryMatched, "9999999999": BeneficiaryMismatched, "": BeneficiaryUnknown}
	for reported, want := range cases {
		if got := MatchBeneficiary(reported, approved); got != want {
			t.Fatalf("%q: %s want %s", reported, got, want)
		}
	}
	if MatchBeneficiary("0123456789", nil) != BeneficiaryUnknown {
		t.Fatal("no approved list is unknown, never matched")
	}
}
