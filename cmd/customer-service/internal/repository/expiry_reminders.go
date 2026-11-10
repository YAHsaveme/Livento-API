package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// ErrNoReminderRecipients is returned by the queue callback when nobody could be emailed; RecordExpiryReminder then rolls the
// reminder rows back (so the next pass retries) and returns 0, nil.
var ErrNoReminderRecipients = errors.New("no reminder recipients")

// ExpiryReminderStore is the persistence of the wallet expiry reminder job.
type ExpiryReminderStore interface {
	// ExpiryReminderTenants pages (by id, ascending) through workspaces that have an active owner with an address.
	ExpiryReminderTenants(ctx context.Context, after string, limit int) ([]string, error)
	// RecordExpiryReminder records the lots not yet reminded and calls queue with exactly those, in ONE transaction, so the
	// email row and the "already reminded" rows commit together. It does nothing (returns 0) when the workspace was already
	// reminded on day (YYYY-MM-DD) or every lot was reminded before. It returns how many lots were newly recorded.
	RecordExpiryReminder(ctx context.Context, tenantID, day string, lots []domain.ExpiringLot,
		queue func(ctx context.Context, tx pgx.Tx, fresh []domain.ExpiringLot) error) (int, error)
	// PurgeExpiryReminders forgets reminders of lots that lapsed before cutoff.
	PurgeExpiryReminders(ctx context.Context, cutoff time.Time) error
}

func (r *PostgresRepository) ExpiryReminderTenants(ctx context.Context, after string, limit int) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT tm.tenant_id::text AS id
		FROM tenant_members tm JOIN users u ON u.id = tm.user_id
		WHERE tm.role = 'owner' AND u.is_active AND btrim(u.email) <> '' AND ($1 = '' OR tm.tenant_id::text > $1)
		ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *PostgresRepository) RecordExpiryReminder(ctx context.Context, tenantID, day string, lots []domain.ExpiringLot,
	queue func(ctx context.Context, tx pgx.Tx, fresh []domain.ExpiringLot) error) (int, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// Serialises two replicas working on the same workspace; the day check below then sees the winner's row.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('wallet_expiry:' || $1::text, 0))`, tenantID); err != nil {
		return 0, err
	}
	var already bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wallet_expiry_reminders WHERE tenant_id = $1::uuid AND reminded_on = $2::date)`,
		tenantID, day).Scan(&already); err != nil || already {
		return 0, err
	}
	fresh := make([]domain.ExpiringLot, 0, len(lots))
	for _, lot := range lots {
		tag, err := tx.Exec(ctx, `INSERT INTO wallet_expiry_reminders (tenant_id, kind, expires_at, reminded_on)
			VALUES ($1::uuid, $2, $3, $4::date) ON CONFLICT DO NOTHING`, tenantID, lot.Kind, lot.ExpiresAt, day)
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() == 1 {
			fresh = append(fresh, lot)
		}
	}
	if len(fresh) == 0 {
		return 0, nil
	}
	if err := queue(ctx, tx, fresh); err != nil {
		if errors.Is(err, ErrNoReminderRecipients) {
			return 0, nil // deferred Rollback drops the reminder rows
		}
		return 0, err
	}
	return len(fresh), tx.Commit(ctx)
}

func (r *PostgresRepository) PurgeExpiryReminders(ctx context.Context, cutoff time.Time) error {
	_, err := r.db.Exec(ctx, `DELETE FROM wallet_expiry_reminders WHERE expires_at < $1`, cutoff)
	return err
}

var _ ExpiryReminderStore = (*PostgresRepository)(nil)
