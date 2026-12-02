package main

import "testing"

func TestApprovedBeneficiariesAreNormalizedAndShortValuesIgnored(t *testing.T) {
	got := approvedBeneficiaries(" 0000-1111-22 , 0937, ,VQR-TEST-7788 ")
	if !got["0000111122"] || !got["VQRTEST7788"] || got["0937"] || len(got) != 2 {
		t.Fatalf("approved accounts: %v", got)
	}
	if len(approvedBeneficiaries("")) != 0 {
		t.Fatal("empty configuration approves nothing")
	}
}
