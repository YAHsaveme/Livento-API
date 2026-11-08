package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// UnitKind is the typed balance an operation works on.
type UnitKind string

const (
	UnitPhoto UnitKind = "photo"
	UnitVideo UnitKind = "video"
)

// UnitKinds lists the kinds in display order.
var UnitKinds = []UnitKind{UnitPhoto, UnitVideo}

func (k UnitKind) Valid() bool { return k == UnitPhoto || k == UnitVideo }

// The unit wallet holds photo units and video units ("lượt tạo ảnh" / "lượt tạo video", 1 unit = 1 lượt) as two typed
// balances of one set of tables (unit_kind). It is separate from the live-minute lots and nothing ever converts between
// minutes, photo units and video units. Every grant is a lot of ONE kind with its own expiry and consumption takes the
// oldest-expiring lot of that kind first (FEFO). All operations are idempotent on (tenant, kind, key).
var (
	ErrUnitWalletInvalid       = errors.New("unit wallet: invalid request")
	ErrUnitWalletInsufficient  = errors.New("unit wallet: not enough units of this kind")
	ErrUnitWalletConflict      = errors.New("unit wallet: idempotency key reused with different content")
	ErrUnitWalletNotFound      = errors.New("unit wallet: consumption not found")
	ErrUnitWalletFenced        = errors.New("unit wallet: consumption key is fenced by an earlier refund of a missing consumption")
	ErrUnitWalletNotRefundable = errors.New("unit wallet: refund exceeds what the consumption can still return")
)

const unitWalletMaxAmount = 1_000_000_000

// UnitWalletGrant adds one lot. AvailableAt defaults to now; a nil ExpiresAt never expires (admin corrections).
type UnitWalletGrant struct {
	AvailableAt *time.Time
	ExpiresAt   *time.Time
	Kind        UnitKind
	TenantID    string
	Amount      int64
	Key         string
	Actor       string
	Reason      string
}

// UnitWalletConsume takes Amount from the spendable lots, oldest expiry first, all or nothing.
type UnitWalletConsume struct {
	Kind     UnitKind
	TenantID string
	Amount   int64
	Key      string
	Actor    string
	Reason   string
}

// UnitWalletRefund returns Amount of the consumption ConsumeKey to the lots it was taken from.
type UnitWalletRefund struct {
	Kind       UnitKind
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

type UnitWalletLot struct {
	ID          string     `json:"id"`
	Granted     int64      `json:"granted"`
	Remaining   int64      `json:"remaining"`
	AvailableAt time.Time  `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

// UnitWalletSummary lists only the spendable lots of ONE kind (available, not expired, remaining > 0), oldest expiry first.
type UnitWalletSummary struct {
	Balance          int64             `json:"balance"`
	Lots             []UnitWalletLot `json:"lots"`
	NearestExpiresAt *time.Time        `json:"nearest_expires_at"`
}

// UnitWalletStore is implemented by the Postgres repository; replayed is true when the key was already applied.
type UnitWalletStore interface {
	Grant(ctx context.Context, in UnitWalletGrant) (replayed bool, err error)
	Consume(ctx context.Context, in UnitWalletConsume) (replayed bool, err error)
	Refund(ctx context.Context, in UnitWalletRefund) (replayed bool, err error)
	Summary(ctx context.Context, tenantID string, kind UnitKind) (UnitWalletSummary, error)
}

func validWalletCommon(kind UnitKind, tenantID string, amount int64, key, actor, reason string) error {
	if !kind.Valid() {
		return fmt.Errorf("%w: unit_kind", ErrUnitWalletInvalid)
	}
	if _, err := uuid.Parse(tenantID); err != nil {
		return fmt.Errorf("%w: tenant_id", ErrUnitWalletInvalid)
	}
	if amount <= 0 || amount > unitWalletMaxAmount {
		return fmt.Errorf("%w: amount", ErrUnitWalletInvalid)
	}
	if n := len(key); n < 1 || n > 200 {
		return fmt.Errorf("%w: key", ErrUnitWalletInvalid)
	}
	if n := len(actor); n < 1 || n > 100 {
		return fmt.Errorf("%w: actor", ErrUnitWalletInvalid)
	}
	if n := len(reason); n < 1 || n > 200 {
		return fmt.Errorf("%w: reason", ErrUnitWalletInvalid)
	}
	return nil
}

func (g UnitWalletGrant) Validate() error {
	if err := validWalletCommon(g.Kind, g.TenantID, g.Amount, g.Key, g.Actor, g.Reason); err != nil {
		return err
	}
	if g.AvailableAt != nil && g.ExpiresAt != nil && !g.ExpiresAt.After(*g.AvailableAt) {
		return fmt.Errorf("%w: expires_at", ErrUnitWalletInvalid)
	}
	return nil
}

func (c UnitWalletConsume) Validate() error {
	return validWalletCommon(c.Kind, c.TenantID, c.Amount, c.Key, c.Actor, c.Reason)
}

func (r UnitWalletRefund) Validate() error {
	if err := validWalletCommon(r.Kind, r.TenantID, r.Amount, r.Key, r.Actor, r.Reason); err != nil {
		return err
	}
	if n := len(r.ConsumeKey); n < 1 || n > 200 || r.ConsumeKey == r.Key {
		return fmt.Errorf("%w: consume_key", ErrUnitWalletInvalid)
	}
	return nil
}

// UnitWalletClawback takes back what is still unspent of the lot made by one grant key (a refunded order). It uses the
// consume path: the lot is reduced and a `consume` ledger entry `clawback:<Key>` records it. Spent unit is never reversed.
type UnitWalletClawback struct {
	Kind     UnitKind
	TenantID string
	GrantKey string
	Key      string
	Actor    string
	Reason   string
}

// UnitWalletClawbackResult: Recovered <= Granted; the rest was spent, expired or the lot is unknown (LotFound=false).
type UnitWalletClawbackResult struct {
	Granted   int64 `json:"granted"`
	Recovered int64 `json:"recovered"`
	LotFound  bool  `json:"lot_found"`
	Replayed  bool  `json:"replayed"`
}

type UnitWalletClawbacker interface {
	Clawback(ctx context.Context, in UnitWalletClawback) (UnitWalletClawbackResult, error)
}

func (c UnitWalletClawback) Validate() error {
	if !c.Kind.Valid() {
		return fmt.Errorf("%w: unit_kind", ErrUnitWalletInvalid)
	}
	if _, err := uuid.Parse(c.TenantID); err != nil {
		return fmt.Errorf("%w: tenant_id", ErrUnitWalletInvalid)
	}
	for _, f := range []struct {
		v   string
		max int
	}{{c.GrantKey, 200}, {c.Key, 190}, {c.Actor, 100}, {c.Reason, 200}} {
		if n := len(f.v); n < 1 || n > f.max {
			return fmt.Errorf("%w: field length", ErrUnitWalletInvalid)
		}
	}
	return nil
}

// UnitWalletAdminLot / Entry / View: the platform administrator's read (newest 100 lots with their source key, exhausted and
// expired ones included, and the newest `limit` ledger entries, 1..100, default 20).
type UnitWalletAdminLot struct {
	ID          string     `json:"id"`
	SourceKey   string     `json:"source_key"`
	Granted     int64      `json:"granted"`
	Remaining   int64      `json:"remaining"`
	AvailableAt time.Time  `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

type UnitWalletAdminEntry struct {
	Kind      string    `json:"kind"`
	Amount    int64     `json:"amount"`
	Key       string    `json:"key"`
	RefKey    *string   `json:"ref_key"`
	ActorID   string    `json:"actor_id"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

type UnitWalletAdminView struct {
	Balance          int64                    `json:"balance"` // spendable balance over ALL lots
	NearestExpiresAt *time.Time               `json:"nearest_expires_at"`
	Lots             []UnitWalletAdminLot   `json:"lots"`
	Ledger           []UnitWalletAdminEntry `json:"ledger"`
}

// UnitWalletAdminViewer is optional on a store (the Postgres one implements it).
type UnitWalletAdminViewer interface {
	AdminView(ctx context.Context, tenantID string, kind UnitKind, limit int) (UnitWalletAdminView, error)
}
