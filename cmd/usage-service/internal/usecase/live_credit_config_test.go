package usecase_test

import (
	"testing"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

func TestLiveCreditConfigRejectsARenewMarginAboveTheLease(t *testing.T) {
	if err := (usecase.LiveCreditConfig{}).Validate(); err != nil {
		t.Fatalf("the defaults (15 s margin, 60 s lease) are valid: %v", err)
	}
	if err := (usecase.LiveCreditConfig{LeaseMS: 60000, GoLiveMinLeaseMS: 60000}).Validate(); err != nil {
		t.Fatalf("a margin equal to the lease still lets a full lease start: %v", err)
	}
	if err := (usecase.LiveCreditConfig{LeaseMS: 60000, GoLiveMinLeaseMS: 120000}).Validate(); err == nil {
		t.Fatal("a margin above the lease must be refused: no first lease could ever satisfy it")
	}
}
