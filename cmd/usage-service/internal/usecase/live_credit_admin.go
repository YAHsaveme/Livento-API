package usecase

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Group 3A: what a platform administrator can do to the live-minute wallet besides granting (grants are in
// live_credit_lease.go): deduct minutes, and read every lot with its source plus the recent movements.

var ErrLiveCreditInsufficient = errors.New("live credit: insufficient balance")

const (
	adminViewMaxLimit = 100
	adminViewLotCap   = 100
)

// DeductInput removes AmountMS from the spendable lots, oldest expiry first, all or nothing. The key must be in the
// admin: namespace (an operator command id) and is idempotent: a replay must match amount, actor and reason.
type DeductInput struct {
	TenantID string
	AmountMS int64
	Actor    string
	Reason   string
	Key      string
}

func validateDeduct(in DeductInput) (DeductInput, error) {
	const maxMS = int64(365 * 24 * 60 * 60 * 1000)
	if _, err := uuid.Parse(in.TenantID); err != nil || in.AmountMS <= 0 || in.AmountMS > maxMS ||
		strings.TrimSpace(in.Actor) == "" || strings.TrimSpace(in.Reason) == "" ||
		!strings.HasPrefix(in.Key, grantKeyAdminPref) || len(in.Key) > 200 ||
		utf8.RuneCountInString(in.Reason) > 64 || utf8.RuneCountInString(in.Actor) > 255 {
		return in, ErrLiveCreditInvalid
	}
	in.TenantID = strings.ToLower(in.TenantID)
	return in, nil
}

type lotDeductor interface {
	DeductLots(ctx context.Context, amountMS int64) error
}

// Deduct records an operator `adjustment` debit (no session) and takes the minutes from the lots in the same transaction.
func (s *LiveCreditLeases) Deduct(ctx context.Context, in DeductInput) (balanceMS int64, replayed bool, err error) {
	in, err = validateDeduct(in)
	if err != nil {
		return 0, false, err
	}
	entry := LiveCreditEntry{Kind: "adjustment", Direction: "debit", AmountMS: in.AmountMS, ReasonCode: in.Reason, ActorID: in.Actor,
		IdempotencyKey: "deduct:" + in.Key, Basis: map[string]any{"source": "admin_deduct"}}
	err = s.store.InTenantTx(ctx, in.TenantID, func(tx LiveCreditTx) error {
		if err := tx.LockTenant(ctx); err != nil {
			return err
		}
		if timed, ok := tx.(interface{ SetCreditTime(time.Time) }); ok {
			timed.SetCreditTime(s.clock())
		}
		deductor, ok := tx.(lotDeductor)
		if !ok {
			return errors.New("live credit store cannot deduct")
		}
		prior, err := tx.EntryByKey(ctx, in.TenantID, entry.IdempotencyKey)
		if err != nil {
			return err
		}
		if prior != nil {
			if prior.Kind != entry.Kind || prior.Direction != entry.Direction || prior.AmountMS != in.AmountMS ||
				prior.ActorID != in.Actor || prior.ReasonCode != in.Reason {
				return ErrLiveCreditConflict
			}
			replayed = true
		} else {
			if err := deductor.DeductLots(ctx, in.AmountMS); err != nil {
				return err
			}
			if _, err := tx.InsertEntry(ctx, in.TenantID, entry); err != nil {
				return err
			}
		}
		credits, debits, err := tx.Balance(ctx)
		balanceMS = credits - debits
		return err
	})
	return balanceMS, replayed, err
}

// LiveCreditAdminLot is one lot of the minute wallet with the key that created it (admin command, order, legacy).
type LiveCreditAdminLot struct {
	ID          string     `json:"id"`
	SourceKey   string     `json:"source_key"`
	GrantedMS   int64      `json:"granted_ms"`
	RemainingMS int64      `json:"remaining_ms"`
	AvailableAt time.Time  `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

// LiveCreditAdminEntry is one wallet movement (grant or adjustment; per-session usage entries are not listed).
type LiveCreditAdminEntry struct {
	Kind       string    `json:"kind"`
	Direction  string    `json:"direction"`
	AmountMS   int64     `json:"amount_ms"`
	ReasonCode string    `json:"reason_code"`
	ActorID    string    `json:"actor_id"`
	Key        string    `json:"key"`
	CreatedAt  time.Time `json:"created_at"`
}

type LiveCreditAdminView struct {
	BalanceMS        int64                  `json:"balance_ms"` // net spendable balance over ALL lots (negative lots included)
	NearestExpiresAt *time.Time             `json:"nearest_expires_at"`
	Lots             []LiveCreditAdminLot   `json:"lots"`
	Ledger           []LiveCreditAdminEntry `json:"ledger"`
}

type adminViewer interface {
	AdminLots(ctx context.Context) ([]LiveCreditAdminLot, error)
	AdminLedger(ctx context.Context, limit int) ([]LiveCreditAdminEntry, error)
	AdminTotals(ctx context.Context) (int64, *time.Time, error)
	// AdminPrepare takes the tenant lock and initializes the lots (a tenant with a legacy ledger balance has none yet).
	AdminPrepare(ctx context.Context) error
}

// AdminView is the platform administrator's read: the 100 newest lots (exhausted and expired ones included, so the
// operator sees where minutes went) and the `limit` newest movements (1..100, default 20).
func (s *LiveCreditLeases) AdminView(ctx context.Context, tenantID string, limit int) (LiveCreditAdminView, error) {
	out := LiveCreditAdminView{Lots: []LiveCreditAdminLot{}, Ledger: []LiveCreditAdminEntry{}}
	if _, err := uuid.Parse(tenantID); err != nil {
		return out, ErrLiveCreditInvalid
	}
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, adminViewMaxLimit)
	err := s.store.InTenantTx(ctx, strings.ToLower(tenantID), func(tx LiveCreditTx) error {
		viewer, ok := tx.(adminViewer)
		if !ok {
			return errors.New("live credit store cannot list lots")
		}
		var err error
		if timed, ok := tx.(interface{ SetCreditTime(time.Time) }); ok {
			timed.SetCreditTime(s.clock())
		}
		if err = viewer.AdminPrepare(ctx); err != nil {
			return err
		}
		if out.BalanceMS, out.NearestExpiresAt, err = viewer.AdminTotals(ctx); err != nil {
			return err
		}
		if out.Lots, err = viewer.AdminLots(ctx); err != nil {
			return err
		}
		out.Ledger, err = viewer.AdminLedger(ctx, limit)
		return err
	})
	return out, err
}
