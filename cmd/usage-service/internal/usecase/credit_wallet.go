package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// The credit wallet holds the shared photo/video credit (1 credit = 1000 VND; photo 5, video 49). It is a
// separate wallet from the live-minute lots and the two never convert. Every grant is a lot with its own
// expiry and consumption takes the oldest-expiring lot first (FEFO). All operations are idempotent on a key.
var (
	ErrCreditWalletInvalid       = errors.New("credit wallet: invalid request")
	ErrCreditWalletInsufficient  = errors.New("credit wallet: insufficient credit")
	ErrCreditWalletConflict      = errors.New("credit wallet: idempotency key reused with different content")
	ErrCreditWalletNotFound      = errors.New("credit wallet: consumption not found")
	ErrCreditWalletFenced        = errors.New("credit wallet: consumption key is fenced by an earlier refund of a missing consumption")
	ErrCreditWalletNotRefundable = errors.New("credit wallet: refund exceeds what the consumption can still return")
)

const creditWalletMaxAmount = 1_000_000_000

// CreditWalletGrant adds one lot. AvailableAt defaults to now; a nil ExpiresAt never expires (admin corrections).
type CreditWalletGrant struct {
	AvailableAt *time.Time
	ExpiresAt   *time.Time
	TenantID    string
	Amount      int64
	Key         string
	Actor       string
	Reason      string
}

// CreditWalletConsume takes Amount from the spendable lots, oldest expiry first, all or nothing.
type CreditWalletConsume struct {
	TenantID string
	Amount   int64
	Key      string
	Actor    string
	Reason   string
}

// CreditWalletRefund returns Amount of the consumption ConsumeKey to the lots it was taken from.
type CreditWalletRefund struct {
	TenantID   string
	ConsumeKey string
	Amount     int64
	Key        string
	Actor      string
	Reason     string
	// FenceIfMissing makes a refund of an unknown consumption key leave a fence (a later consume of the key is rejected).
	// Only the media-order compensation sets it; every other caller keeps the plain "not found" with no side effect.
	FenceIfMissing bool
}

type CreditWalletLot struct {
	ID          string     `json:"id"`
	Granted     int64      `json:"granted"`
	Remaining   int64      `json:"remaining"`
	AvailableAt time.Time  `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

// CreditWalletSummary lists only the spendable lots (available, not expired, remaining > 0), oldest expiry first.
type CreditWalletSummary struct {
	Balance          int64             `json:"balance"`
	Lots             []CreditWalletLot `json:"lots"`
	NearestExpiresAt *time.Time        `json:"nearest_expires_at"`
}

// CreditWalletStore is implemented by the Postgres repository; replayed is true when the key was already applied.
type CreditWalletStore interface {
	Grant(ctx context.Context, in CreditWalletGrant) (replayed bool, err error)
	Consume(ctx context.Context, in CreditWalletConsume) (replayed bool, err error)
	Refund(ctx context.Context, in CreditWalletRefund) (replayed bool, err error)
	Summary(ctx context.Context, tenantID string) (CreditWalletSummary, error)
}

func validWalletCommon(tenantID string, amount int64, key, actor, reason string) error {
	if _, err := uuid.Parse(tenantID); err != nil {
		return fmt.Errorf("%w: tenant_id", ErrCreditWalletInvalid)
	}
	if amount <= 0 || amount > creditWalletMaxAmount {
		return fmt.Errorf("%w: amount", ErrCreditWalletInvalid)
	}
	if n := len(key); n < 1 || n > 200 {
		return fmt.Errorf("%w: key", ErrCreditWalletInvalid)
	}
	if n := len(actor); n < 1 || n > 100 {
		return fmt.Errorf("%w: actor", ErrCreditWalletInvalid)
	}
	if n := len(reason); n < 1 || n > 200 {
		return fmt.Errorf("%w: reason", ErrCreditWalletInvalid)
	}
	return nil
}

func (g CreditWalletGrant) Validate() error {
	if err := validWalletCommon(g.TenantID, g.Amount, g.Key, g.Actor, g.Reason); err != nil {
		return err
	}
	if g.AvailableAt != nil && g.ExpiresAt != nil && !g.ExpiresAt.After(*g.AvailableAt) {
		return fmt.Errorf("%w: expires_at", ErrCreditWalletInvalid)
	}
	return nil
}

func (c CreditWalletConsume) Validate() error {
	return validWalletCommon(c.TenantID, c.Amount, c.Key, c.Actor, c.Reason)
}

func (r CreditWalletRefund) Validate() error {
	if err := validWalletCommon(r.TenantID, r.Amount, r.Key, r.Actor, r.Reason); err != nil {
		return err
	}
	if n := len(r.ConsumeKey); n < 1 || n > 200 || r.ConsumeKey == r.Key {
		return fmt.Errorf("%w: consume_key", ErrCreditWalletInvalid)
	}
	return nil
}

// CreditWalletClawback takes back what is still unspent of the lot made by one grant key (a refunded order). It uses the
// consume path: the lot is reduced and a `consume` ledger entry `clawback:<Key>` records it. Spent credit is never reversed.
type CreditWalletClawback struct {
	TenantID string
	GrantKey string
	Key      string
	Actor    string
	Reason   string
}

// CreditWalletClawbackResult: Recovered <= Granted; the rest was spent, expired or the lot is unknown (LotFound=false).
type CreditWalletClawbackResult struct {
	Granted   int64 `json:"granted"`
	Recovered int64 `json:"recovered"`
	LotFound  bool  `json:"lot_found"`
	Replayed  bool  `json:"replayed"`
}

type CreditWalletClawbacker interface {
	Clawback(ctx context.Context, in CreditWalletClawback) (CreditWalletClawbackResult, error)
}

func (c CreditWalletClawback) Validate() error {
	if _, err := uuid.Parse(c.TenantID); err != nil {
		return fmt.Errorf("%w: tenant_id", ErrCreditWalletInvalid)
	}
	for _, f := range []struct {
		v   string
		max int
	}{{c.GrantKey, 200}, {c.Key, 190}, {c.Actor, 100}, {c.Reason, 200}} {
		if n := len(f.v); n < 1 || n > f.max {
			return fmt.Errorf("%w: field length", ErrCreditWalletInvalid)
		}
	}
	return nil
}

// CreditWalletAdminLot / Entry / View: the platform administrator's read (newest 100 lots with their source key, exhausted and
// expired ones included, and the newest `limit` ledger entries, 1..100, default 20).
type CreditWalletAdminLot struct {
	ID          string     `json:"id"`
	SourceKey   string     `json:"source_key"`
	Granted     int64      `json:"granted"`
	Remaining   int64      `json:"remaining"`
	AvailableAt time.Time  `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

type CreditWalletAdminEntry struct {
	Kind      string    `json:"kind"`
	Amount    int64     `json:"amount"`
	Key       string    `json:"key"`
	RefKey    *string   `json:"ref_key"`
	ActorID   string    `json:"actor_id"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

type CreditWalletAdminView struct {
	Balance          int64                    `json:"balance"` // spendable balance over ALL lots
	NearestExpiresAt *time.Time               `json:"nearest_expires_at"`
	Lots             []CreditWalletAdminLot   `json:"lots"`
	Ledger           []CreditWalletAdminEntry `json:"ledger"`
}

// CreditWalletAdminViewer is optional on a store (the Postgres one implements it).
type CreditWalletAdminViewer interface {
	AdminView(ctx context.Context, tenantID string, limit int) (CreditWalletAdminView, error)
}
