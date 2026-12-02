package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// Fail-closed validation of the OC3 finance commands (ADR-003/006/009). The store is a recorder: anything that reaches
// it passed validation. Synthetic data only.

type recordingFinanceStore struct{ calls []string }

func (s *recordingFinanceStore) ProposeClaim(_ context.Context, _ domain.FinanceActor, _ string, hash []byte, in domain.ManualClaimInput) (domain.ManualClaim, bool, error) {
	s.calls = append(s.calls, "propose:"+in.BeneficiaryAccount)
	return domain.ManualClaim{State: "proposed"}, false, nil
}
func (s *recordingFinanceStore) ApproveClaim(context.Context, domain.FinanceActor, string) (domain.ManualClaim, error) {
	s.calls = append(s.calls, "approve")
	return domain.ManualClaim{}, nil
}
func (s *recordingFinanceStore) RejectClaim(context.Context, domain.FinanceActor, string, string) (domain.ManualClaim, error) {
	s.calls = append(s.calls, "reject")
	return domain.ManualClaim{}, nil
}
func (s *recordingFinanceStore) GetClaim(context.Context, string) (domain.ManualClaim, error) {
	return domain.ManualClaim{}, nil
}
func (s *recordingFinanceStore) UploadEvidence(_ context.Context, _ domain.FinanceActor, in domain.EvidenceUpload, years int) (domain.EvidenceDocument, error) {
	s.calls = append(s.calls, "upload:"+in.OriginalFilename)
	return domain.EvidenceDocument{}, nil
}
func (s *recordingFinanceStore) ReadEvidence(context.Context, domain.FinanceActor, string) (domain.EvidenceDocument, error) {
	return domain.EvidenceDocument{}, nil
}
func (s *recordingFinanceStore) LinkEvidence(context.Context, domain.FinanceActor, string, string, string) error {
	return nil
}
func (s *recordingFinanceStore) SetTenantClassification(context.Context, domain.FinanceActor, string, string, string, int64) (int64, error) {
	s.calls = append(s.calls, "classify")
	return 1, nil
}
func (s *recordingFinanceStore) ResolveReviewItem(context.Context, domain.FinanceActor, string, string) error {
	return nil
}

var testNow = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func financeUnderTest(approved map[string]bool) (*Finance, *recordingFinanceStore) {
	store := &recordingFinanceStore{}
	return NewFinance(store, FinanceConfig{ClaimsEnabled: true, EvidenceEnabled: true, ApprovedBeneficiaries: approved,
		Now: func() time.Time { return testNow }}), store
}

func validClaim() domain.ManualClaimInput {
	return domain.ManualClaimInput{Kind: "settlement", OrderID: uuid.NewString(), AmountVND: 499_000, BankEffectiveAt: testNow.Add(-time.Hour),
		BankReference: "BANK-TEST-1", BeneficiaryAccount: "0000-1111-22", EvidenceDocumentID: uuid.NewString()}
}

func operator() domain.FinanceActor {
	return domain.FinanceActor{Subject: uuid.NewString(), Session: uuid.NewString()}
}

func TestClaimsFailClosedWithoutAnApprovedBeneficiary(t *testing.T) {
	f, store := financeUnderTest(nil)
	if _, _, err := f.ProposeClaim(context.Background(), operator(), uuid.NewString(), validClaim()); !errors.Is(err, domain.ErrBeneficiaryNotMatched) {
		t.Fatalf("no approved list: nothing can be proposed: %v", err)
	}
	f, store = financeUnderTest(map[string]bool{"0000111122": true})
	if _, _, err := f.ProposeClaim(context.Background(), operator(), uuid.NewString(), validClaim()); err != nil || len(store.calls) != 1 || store.calls[0] != "propose:0000111122" {
		t.Fatalf("an approved receiving account passes, normalized: %v %v", err, store.calls)
	}
	other := validClaim()
	other.BeneficiaryAccount = "9999-8888-77"
	if _, _, err := f.ProposeClaim(context.Background(), operator(), uuid.NewString(), other); !errors.Is(err, domain.ErrBeneficiaryNotMatched) {
		t.Fatalf("another account is refused: %v", err)
	}
}

func TestClaimInputsAreValidatedBeforeTheStore(t *testing.T) {
	f, store := financeUnderTest(map[string]bool{"0000111122": true})
	cases := map[string]func(*domain.ManualClaimInput){
		"future bank time":   func(c *domain.ManualClaimInput) { c.BankEffectiveAt = testNow.Add(time.Hour) },
		"ancient bank time":  func(c *domain.ManualClaimInput) { c.BankEffectiveAt = testNow.AddDate(-2, 0, 0) },
		"zero amount":        func(c *domain.ManualClaimInput) { c.AmountVND = 0 },
		"unknown kind":       func(c *domain.ManualClaimInput) { c.Kind = "adjustment" },
		"control characters": func(c *domain.ManualClaimInput) { c.BankReference = "REF\r\nInjected" },
		"bad order id":       func(c *domain.ManualClaimInput) { c.OrderID = "1" },
		"no evidence":        func(c *domain.ManualClaimInput) { c.EvidenceDocumentID = "" },
		"long note":          func(c *domain.ManualClaimInput) { c.Note = strings.Repeat("x", 501) },
	}
	for name, mutate := range cases {
		in := validClaim()
		mutate(&in)
		if _, _, err := f.ProposeClaim(context.Background(), operator(), uuid.NewString(), in); !errors.Is(err, domain.ErrInvalidInput) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, _, err := f.ProposeClaim(context.Background(), operator(), "not-a-uuid", validClaim()); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("the idempotency key is a UUID: %v", err)
	}
	if _, _, err := f.ProposeClaim(context.Background(), domain.FinanceActor{Subject: "x"}, uuid.NewString(), validClaim()); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("an unauthenticated actor never reaches the store: %v", err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("nothing invalid reached the store: %v", store.calls)
	}
}

func TestFinanceSwitchesAreOffByDefault(t *testing.T) {
	f := NewFinance(&recordingFinanceStore{}, FinanceConfig{})
	if _, _, err := f.ProposeClaim(context.Background(), operator(), uuid.NewString(), validClaim()); !errors.Is(err, domain.ErrFinanceDisabled) {
		t.Fatalf("claims disabled: %v", err)
	}
	if _, err := f.UploadEvidence(context.Background(), operator(), domain.EvidenceUpload{}); !errors.Is(err, domain.ErrFinanceDisabled) {
		t.Fatalf("evidence disabled: %v", err)
	}
}

func TestEvidenceTypeMustMatchItsBytesAndNamesAreSanitized(t *testing.T) {
	f, store := financeUnderTest(nil)
	up := func(media, name string, content []byte) error {
		_, err := f.UploadEvidence(context.Background(), operator(), domain.EvidenceUpload{Kind: "bank_statement", MediaType: media, OriginalFilename: name, Content: content})
		return err
	}
	if err := up("application/pdf", "statement.pdf", []byte("\x89PNG\r\n\x1a\nnot a pdf")); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("a PNG declared as PDF is refused: %v", err)
	}
	if err := up("text/csv", "s.csv", []byte("a,b\x00c")); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("binary content declared as CSV is refused: %v", err)
	}
	if err := up("application/x-msdownload", "x.exe", []byte("MZ")); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("unlisted types are refused: %v", err)
	}
	if err := up("application/pdf", "../../etc/sao-ke tháng 11.pdf", []byte("%PDF-1.7 TEST")); err != nil {
		t.Fatal(err)
	}
	if len(store.calls) != 1 || store.calls[0] != "upload:sao-ke tháng 11.pdf" {
		t.Fatalf("only the base name is kept: %v", store.calls)
	}
	if err := up("application/pdf", "x\r\ny.pdf", []byte("%PDF-1.7")); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("control characters in names are refused: %v", err)
	}
	big := make([]byte, MaxEvidenceBytes+1)
	copy(big, "%PDF-")
	if err := up("application/pdf", "big.pdf", big); !errors.Is(err, domain.ErrInvalidInput) {
		t.Fatalf("over 10 MiB is refused: %v", err)
	}
}
