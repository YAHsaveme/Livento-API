package repository

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/livento/livento/cmd/usage-service/internal/usecase"
)

// PostgresCreditWallet stores the photo/video credit wallet (migration 000100). Every operation runs in one
// tenant-scoped transaction (RLS via app.current_tenant) that first takes a per-tenant advisory lock, so the
// idempotency check, the FEFO walk and the writes of one tenant are serialized and atomic.
type PostgresCreditWallet struct {
	db  *pgxpool.Pool
	now func() time.Time
}

func NewPostgresCreditWallet(db *pgxpool.Pool) *PostgresCreditWallet {
	return &PostgresCreditWallet{db: db, now: time.Now}
}

var _ usecase.CreditWalletStore = (*PostgresCreditWallet)(nil)

func (w *PostgresCreditWallet) tx(ctx context.Context, tenantID string, fn func(pgx.Tx, time.Time) error) error {
	tx, err := w.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenantID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('credit_wallet:' || $1::text, 0))`, tenantID); err != nil {
		return err
	}
	if err := fn(tx, w.now().UTC()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// priorEntry reports an earlier ledger entry with the same key, if any.
func priorEntry(ctx context.Context, tx pgx.Tx, tenantID, key string) (kind string, amount int64, refKey string, found bool, err error) {
	var ref *string
	err = tx.QueryRow(ctx, `SELECT entry_kind, amount, ref_key FROM credit_wallet_ledger WHERE tenant_id = $1 AND idempotency_key = $2`,
		tenantID, key).Scan(&kind, &amount, &ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, "", false, nil
	}
	if ref != nil {
		refKey = *ref
	}
	return kind, amount, refKey, err == nil, err
}

func addLedger(ctx context.Context, tx pgx.Tx, tenantID, kind string, amount int64, key, ref, actor, reason string) error {
	_, err := tx.Exec(ctx, `INSERT INTO credit_wallet_ledger (tenant_id, entry_kind, amount, idempotency_key, ref_key, actor_id, reason)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7)`, tenantID, kind, amount, key, ref, actor, reason)
	return err
}

func (w *PostgresCreditWallet) Grant(ctx context.Context, in usecase.CreditWalletGrant) (bool, error) {
	if err := in.Validate(); err != nil {
		return false, err
	}
	replayed := false
	err := w.tx(ctx, in.TenantID, func(tx pgx.Tx, now time.Time) error {
		kind, amount, _, found, err := priorEntry(ctx, tx, in.TenantID, in.Key)
		if err != nil {
			return err
		}
		if found {
			var sameExpiry bool
			if kind == "grant" && amount == in.Amount {
				err = tx.QueryRow(ctx, `SELECT expires_at IS NOT DISTINCT FROM $3::timestamptz
					AND ($4::timestamptz IS NULL OR available_at = $4::timestamptz) FROM credit_wallet_lots
					WHERE tenant_id = $1 AND grant_key = $2`, in.TenantID, in.Key, in.ExpiresAt, in.AvailableAt).Scan(&sameExpiry)
				if err != nil {
					return err
				}
			}
			if !sameExpiry {
				return usecase.ErrCreditWalletConflict
			}
			replayed = true
			return nil
		}
		if _, err := tx.Exec(ctx, `INSERT INTO credit_wallet_lots (tenant_id, grant_key, granted, remaining, available_at, expires_at)
			VALUES ($1, $2, $3, $3, COALESCE($4::timestamptz, $5::timestamptz), $6::timestamptz)`,
			in.TenantID, in.Key, in.Amount, in.AvailableAt, now, in.ExpiresAt); err != nil {
			return err
		}
		return addLedger(ctx, tx, in.TenantID, "grant", in.Amount, in.Key, "", in.Actor, in.Reason)
	})
	return replayed, err
}

type walletLotRow struct {
	id      string
	amount  int64
	revoked bool
}

func (w *PostgresCreditWallet) Consume(ctx context.Context, in usecase.CreditWalletConsume) (bool, error) {
	if err := in.Validate(); err != nil {
		return false, err
	}
	replayed := false
	err := w.tx(ctx, in.TenantID, func(tx pgx.Tx, now time.Time) error {
		kind, amount, _, found, err := priorEntry(ctx, tx, in.TenantID, in.Key)
		if err != nil {
			return err
		}
		if found {
			if kind != "consume" || amount != in.Amount {
				return usecase.ErrCreditWalletConflict
			}
			replayed = true
			return nil
		}
		// A refund of this key arrived before any consumption (a worker paused after its checks): the attempt was closed, so
		// a late consume must not charge. The fence and this check run under the same per-tenant lock.
		var fenced bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM credit_wallet_fences WHERE tenant_id = $1 AND consume_key = $2)`, in.TenantID, in.Key).Scan(&fenced); err != nil {
			return err
		}
		if fenced {
			return usecase.ErrCreditWalletFenced
		}
		rows, err := tx.Query(ctx, `SELECT id::text, remaining FROM credit_wallet_lots
			WHERE tenant_id = $1 AND remaining > 0 AND available_at <= $2 AND (expires_at IS NULL OR expires_at > $2)
			ORDER BY expires_at ASC NULLS LAST, available_at, id FOR UPDATE`, in.TenantID, now)
		if err != nil {
			return err
		}
		var takes []walletLotRow
		need := in.Amount
		for rows.Next() && need > 0 {
			var lot walletLotRow
			if err := rows.Scan(&lot.id, &lot.amount); err != nil {
				rows.Close()
				return err
			}
			lot.amount = min(lot.amount, need)
			need -= lot.amount
			takes = append(takes, lot)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if need > 0 {
			return usecase.ErrCreditWalletInsufficient
		}
		for _, t := range takes {
			if _, err := tx.Exec(ctx, `UPDATE credit_wallet_lots SET remaining = remaining - $2 WHERE id = $1::uuid`, t.id, t.amount); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO credit_wallet_allocations (tenant_id, consume_key, lot_id, amount) VALUES ($1, $2, $3::uuid, $4)`,
				in.TenantID, in.Key, t.id, t.amount); err != nil {
				return err
			}
		}
		return addLedger(ctx, tx, in.TenantID, "consume", in.Amount, in.Key, "", in.Actor, in.Reason)
	})
	return replayed, err
}

func (w *PostgresCreditWallet) Refund(ctx context.Context, in usecase.CreditWalletRefund) (bool, error) {
	if err := in.Validate(); err != nil {
		return false, err
	}
	replayed, missing := false, false
	err := w.tx(ctx, in.TenantID, func(tx pgx.Tx, now time.Time) error {
		kind, amount, ref, found, err := priorEntry(ctx, tx, in.TenantID, in.Key)
		if err != nil {
			return err
		}
		if found {
			if kind != "refund" || amount != in.Amount || ref != in.ConsumeKey {
				return usecase.ErrCreditWalletConflict
			}
			replayed = true
			return nil
		}
		kind, _, _, found, err = priorEntry(ctx, tx, in.TenantID, in.ConsumeKey)
		if err != nil {
			return err
		}
		if !found || kind != "consume" {
			if !found && in.FenceIfMissing {
				// Nothing was consumed under this key yet: leave a durable fence (only when the caller asked for it; committed with this transaction) so a late
				// consume of the same key is rejected, then report "not found" after the commit.
				if _, err := tx.Exec(ctx, `INSERT INTO credit_wallet_fences (tenant_id, consume_key) VALUES ($1, $2) ON CONFLICT DO NOTHING`, in.TenantID, in.ConsumeKey); err != nil {
					return err
				}
			}
			missing = true
			return nil
		}
		// Return to the original lots, oldest expiry first; a refund into an expired lot stays unspendable.
		rows, err := tx.Query(ctx, `SELECT a.lot_id::text, a.amount - a.refunded, l.revoked_at IS NOT NULL FROM credit_wallet_allocations a
			JOIN credit_wallet_lots l ON l.id = a.lot_id
			WHERE a.tenant_id = $1 AND a.consume_key = $2 AND a.refunded < a.amount
			ORDER BY l.expires_at ASC NULLS LAST, l.available_at, l.id FOR UPDATE OF a, l`, in.TenantID, in.ConsumeKey)
		if err != nil {
			return err
		}
		var gives []walletLotRow
		need := in.Amount
		for rows.Next() && need > 0 {
			var lot walletLotRow
			if err := rows.Scan(&lot.id, &lot.amount, &lot.revoked); err != nil {
				rows.Close()
				return err
			}
			lot.amount = min(lot.amount, need)
			need -= lot.amount
			gives = append(gives, lot)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if need > 0 {
			return usecase.ErrCreditWalletNotRefundable
		}
		// A lot revoked by an order refund never gets spendable balance back: the consumption is still marked refunded (so it cannot be
		// refunded twice) and the ledger entry says the credit was not restored.
		var notRestored int64
		for _, g := range gives {
			if g.revoked {
				notRestored += g.amount
			} else if _, err := tx.Exec(ctx, `UPDATE credit_wallet_lots SET remaining = remaining + $2 WHERE id = $1::uuid`, g.id, g.amount); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE credit_wallet_allocations SET refunded = refunded + $4
				WHERE tenant_id = $1 AND consume_key = $2 AND lot_id = $3::uuid`, in.TenantID, in.ConsumeKey, g.id, g.amount); err != nil {
				return err
			}
		}
		reason := in.Reason
		if notRestored > 0 {
			rs := []rune("revoked-not-restored:" + strconv.FormatInt(notRestored, 10) + " " + in.Reason)
			reason = string(rs[:min(200, len(rs))])
		}
		return addLedger(ctx, tx, in.TenantID, "refund", in.Amount, in.Key, in.ConsumeKey, in.Actor, reason)
	})
	if err == nil && missing {
		return false, usecase.ErrCreditWalletNotFound
	}
	return replayed, err
}

var _ usecase.CreditWalletClawbacker = (*PostgresCreditWallet)(nil)

// Clawback implements usecase.CreditWalletClawbacker. Same tenant lock and consume semantics as Consume, but aimed at ONE lot.
func (w *PostgresCreditWallet) Clawback(ctx context.Context, in usecase.CreditWalletClawback) (usecase.CreditWalletClawbackResult, error) {
	var out usecase.CreditWalletClawbackResult
	if err := in.Validate(); err != nil {
		return out, err
	}
	key := "clawback:" + in.Key
	err := w.tx(ctx, in.TenantID, func(tx pgx.Tx, now time.Time) error {
		// A stored receipt answers every replay, including a zero-result or missing-lot success, without touching balances.
		var stored []byte
		switch err := tx.QueryRow(ctx, `SELECT result FROM clawback_receipts WHERE tenant_id = $1 AND wallet = 'credit' AND request_key = $2`, in.TenantID, in.Key).Scan(&stored); {
		case err == nil:
			var prior struct {
				GrantKey  string `json:"grant_key"`
				Granted   int64  `json:"granted"`
				Recovered int64  `json:"recovered"`
				LotFound  bool   `json:"lot_found"`
			}
			if err := json.Unmarshal(stored, &prior); err != nil {
				return err
			}
			if prior.GrantKey != in.GrantKey {
				return usecase.ErrCreditWalletConflict
			}
			out = usecase.CreditWalletClawbackResult{Granted: prior.Granted, Recovered: prior.Recovered, LotFound: prior.LotFound, Replayed: true}
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		store := func() error {
			result, err := json.Marshal(map[string]any{"grant_key": in.GrantKey, "granted": out.Granted, "recovered": out.Recovered, "lot_found": out.LotFound})
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO clawback_receipts (tenant_id, wallet, request_key, result) VALUES ($1, 'credit', $2, $3::jsonb)`, in.TenantID, in.Key, string(result))
			return err
		}
		var lotID string
		var remaining int64
		var expires *time.Time
		err := tx.QueryRow(ctx, `SELECT id::text, granted, remaining, expires_at FROM credit_wallet_lots
			WHERE tenant_id = $1 AND grant_key = $2 FOR UPDATE`, in.TenantID, in.GrantKey).Scan(&lotID, &out.Granted, &remaining, &expires)
		if errors.Is(err, pgx.ErrNoRows) {
			return store()
		}
		if err != nil {
			return err
		}
		out.LotFound = true
		// Credit of an expired lot is already unusable: reported as unrecovered, never "recovered".
		if expires == nil || expires.After(now) {
			out.Recovered = max(remaining, 0)
		}
		// The lot is REVOKED even when nothing was left: a later refund of an earlier consumption must not resurrect it.
		if _, err := tx.Exec(ctx, `UPDATE credit_wallet_lots SET remaining = remaining - $2, revoked_at = COALESCE(revoked_at, $3) WHERE id = $1::uuid`, lotID, out.Recovered, now); err != nil {
			return err
		}
		if out.Recovered > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO credit_wallet_allocations (tenant_id, consume_key, lot_id, amount) VALUES ($1, $2, $3::uuid, $4)`,
				in.TenantID, key, lotID, out.Recovered); err != nil {
				return err
			}
			if err := addLedger(ctx, tx, in.TenantID, "consume", out.Recovered, key, in.GrantKey, in.Actor, in.Reason); err != nil {
				return err
			}
		}
		return store()
	})
	return out, err
}

func (w *PostgresCreditWallet) Summary(ctx context.Context, tenantID string) (usecase.CreditWalletSummary, error) {
	out := usecase.CreditWalletSummary{Lots: []usecase.CreditWalletLot{}}
	if _, err := uuid.Parse(tenantID); err != nil {
		return out, usecase.ErrCreditWalletInvalid
	}
	err := w.tx(ctx, tenantID, func(tx pgx.Tx, now time.Time) error {
		rows, err := tx.Query(ctx, `SELECT id::text, granted, remaining, available_at, expires_at FROM credit_wallet_lots
			WHERE tenant_id = $1 AND remaining > 0 AND available_at <= $2 AND (expires_at IS NULL OR expires_at > $2)
			ORDER BY expires_at ASC NULLS LAST, available_at, id`, tenantID, now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l usecase.CreditWalletLot
			if err := rows.Scan(&l.ID, &l.Granted, &l.Remaining, &l.AvailableAt, &l.ExpiresAt); err != nil {
				return err
			}
			out.Balance += l.Remaining
			if out.NearestExpiresAt == nil && l.ExpiresAt != nil {
				out.NearestExpiresAt = l.ExpiresAt
			}
			out.Lots = append(out.Lots, l)
		}
		return rows.Err()
	})
	return out, err
}

var _ usecase.CreditWalletAdminViewer = (*PostgresCreditWallet)(nil)

func (w *PostgresCreditWallet) AdminView(ctx context.Context, tenantID string, limit int) (usecase.CreditWalletAdminView, error) {
	out := usecase.CreditWalletAdminView{Lots: []usecase.CreditWalletAdminLot{}, Ledger: []usecase.CreditWalletAdminEntry{}}
	if _, err := uuid.Parse(tenantID); err != nil {
		return out, usecase.ErrCreditWalletInvalid
	}
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	err := w.tx(ctx, tenantID, func(tx pgx.Tx, now time.Time) error {
		if err := tx.QueryRow(ctx, `SELECT COALESCE(SUM(remaining), 0)::bigint, MIN(expires_at) FILTER (WHERE remaining > 0) FROM credit_wallet_lots
			WHERE tenant_id = $1 AND available_at <= $2 AND (expires_at IS NULL OR expires_at > $2)`, tenantID, now).Scan(&out.Balance, &out.NearestExpiresAt); err != nil {
			return err
		}
		lots, err := tx.Query(ctx, `SELECT id::text, grant_key, granted, remaining, available_at, expires_at FROM credit_wallet_lots
			WHERE tenant_id = $1 ORDER BY available_at DESC, id LIMIT 100`, tenantID)
		if err != nil {
			return err
		}
		for lots.Next() {
			var l usecase.CreditWalletAdminLot
			if err := lots.Scan(&l.ID, &l.SourceKey, &l.Granted, &l.Remaining, &l.AvailableAt, &l.ExpiresAt); err != nil {
				lots.Close()
				return err
			}
			out.Lots = append(out.Lots, l)
		}
		lots.Close()
		if err := lots.Err(); err != nil {
			return err
		}
		entries, err := tx.Query(ctx, `SELECT entry_kind, amount, idempotency_key, ref_key, actor_id, reason, created_at FROM credit_wallet_ledger
			WHERE tenant_id = $1 ORDER BY id DESC LIMIT $2`, tenantID, limit)
		if err != nil {
			return err
		}
		defer entries.Close()
		for entries.Next() {
			var e usecase.CreditWalletAdminEntry
			if err := entries.Scan(&e.Kind, &e.Amount, &e.Key, &e.RefKey, &e.ActorID, &e.Reason, &e.CreatedAt); err != nil {
				return err
			}
			out.Ledger = append(out.Ledger, e)
		}
		return entries.Err()
	})
	return out, err
}
