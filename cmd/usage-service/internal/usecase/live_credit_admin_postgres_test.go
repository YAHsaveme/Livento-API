package usecase_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// Group 3A: an operator deduction takes minutes from the lots oldest-expiry-first, is idempotent, never goes below zero and
// shows in the admin view; the view lists every lot with its source key and hides per-session usage entries.
func TestAdminDeductTakesLotsFEFOIsIdempotentAndNeverGoesBelowZero(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	ctx := context.Background()
	soon, later := lcT0.Add(24*time.Hour), lcT0.Add(48*time.Hour)
	avail := lcT0.Add(-time.Hour)
	for _, g := range []usecase.GrantInput{
		{TenantID: s.TenantID, AmountMS: 60_000, Actor: "ops:a", Reason: "later", Key: "admin:late", BasisSource: usecase.GrantSourceAdmin, BasisRef: "late", AvailableAt: &avail, ExpiresAt: &later},
		{TenantID: s.TenantID, AmountMS: 60_000, Actor: "ops:a", Reason: "soon", Key: "admin:soon", BasisSource: usecase.GrantSourceAdmin, BasisRef: "soon", AvailableAt: &avail, ExpiresAt: &soon},
	} {
		if _, _, err := e.leases.GrantWithBasis(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	in := usecase.DeductInput{TenantID: s.TenantID, AmountMS: 90_000, Actor: "ops:b", Reason: "wrong grant", Key: "admin:d1"}
	bal, replayed, err := e.leases.Deduct(ctx, in)
	if err != nil || replayed || bal != 30_000 {
		t.Fatalf("deduct: %d %v %v", bal, replayed, err)
	}
	if bal, replayed, err = e.leases.Deduct(ctx, in); err != nil || !replayed || bal != 30_000 {
		t.Fatalf("a retry must not deduct twice: %d %v %v", bal, replayed, err)
	}
	other := in
	other.AmountMS = 1_000
	if _, _, err = e.leases.Deduct(ctx, other); !errors.Is(err, usecase.ErrLiveCreditConflict) {
		t.Fatalf("the same key with another amount conflicts: %v", err)
	}
	// FEFO: the lot that expires first is emptied first (60 s), the later lot gives 30 s.
	view, err := e.leases.AdminView(ctx, s.TenantID, 0)
	if err != nil {
		t.Fatal(err)
	}
	remaining := map[string]int64{}
	for _, l := range view.Lots {
		remaining[l.SourceKey] = l.RemainingMS
	}
	if remaining["grant:admin:soon"] != 0 || remaining["grant:admin:late"] != 30_000 {
		t.Fatalf("FEFO violated: %+v", remaining)
	}
	if _, _, err = e.leases.Deduct(ctx, usecase.DeductInput{TenantID: s.TenantID, AmountMS: 30_001, Actor: "ops:b", Reason: "too much", Key: "admin:d2"}); !errors.Is(err, usecase.ErrLiveCreditInsufficient) {
		t.Fatalf("a deduction above the balance is refused: %v", err)
	}
	if e.count(`SELECT count(*) FROM live_credit_ledger_entries WHERE tenant_id=$1 AND idempotency_key='deduct:admin:d2'`, s.TenantID) != 0 {
		t.Fatal("a refused deduction leaves no ledger entry")
	}
	for _, bad := range []usecase.DeductInput{
		{TenantID: s.TenantID, AmountMS: 1000, Actor: "ops:b", Reason: "x", Key: "not-admin:1"},
		{TenantID: s.TenantID, AmountMS: 0, Actor: "ops:b", Reason: "x", Key: "admin:z"},
		{TenantID: s.TenantID, AmountMS: 1000, Actor: "", Reason: "x", Key: "admin:z"},
		{TenantID: "nope", AmountMS: 1000, Actor: "a", Reason: "x", Key: "admin:z"},
	} {
		if _, _, err = e.leases.Deduct(ctx, bad); !errors.Is(err, usecase.ErrLiveCreditInvalid) {
			t.Fatalf("invalid deduction %+v: %v", bad, err)
		}
	}
	// The summary the merchant sees agrees with the lots.
	sum, err := e.leases.Summary(ctx, s.TenantID)
	if err != nil || sum.BalanceMS != 30_000 {
		t.Fatalf("summary after deduction: %+v %v", sum, err)
	}
	if len(view.Ledger) != 3 || view.Ledger[0].Kind != "adjustment" || view.Ledger[0].Direction != "debit" || view.Ledger[0].AmountMS != 90_000 || view.Ledger[0].ActorID != "ops:b" {
		t.Fatalf("ledger newest first with the deduction on top: %+v", view.Ledger)
	}
	if limited, err := e.leases.AdminView(ctx, s.TenantID, 1); err != nil || len(limited.Ledger) != 1 {
		t.Fatalf("limit: %+v %v", limited, err)
	}
	if _, err := e.leases.AdminView(ctx, "nope", 5); !errors.Is(err, usecase.ErrLiveCreditInvalid) {
		t.Fatalf("invalid tenant: %v", err)
	}
}
