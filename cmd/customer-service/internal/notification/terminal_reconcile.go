package notification

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/pkg/eventbus"
)

// ReconcileTerminalIntents repairs the commit-to-Kafka gap. Only the migration's
// new-transition ledger is scanned; historical terminal rows are never backfilled.
// Intent acknowledgement, recipient receipts, email and inbox commit together.
func ReconcileTerminalIntents(ctx context.Context, db sessionDB, notifier *OutboxNotifier, limit int) (int, error) {
	if limit < 1 || limit > 100 {
		return 0, errors.New("invalid terminal reconcile limit")
	}
	processed := 0
	for processed < limit {
		found, err := reconcileOneTerminal(ctx, db, notifier)
		if err != nil {
			return processed, err
		}
		if !found {
			return processed, nil
		}
		processed++
	}
	return processed, nil
}

func reconcileOneTerminal(ctx context.Context, db sessionDB, notifier *OutboxNotifier) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var tenant, session string
	err = tx.QueryRow(ctx, `SELECT tenant_id,session_id FROM public.terminal_notification_intents WHERE processed_at IS NULL ORDER BY created_at,session_id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&tenant, &session)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err = enqueueSessionEnded(ctx, tx, notifier, eventbus.Event{TenantID: tenant, SessionID: session}); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE public.terminal_notification_intents SET processed_at=CURRENT_TIMESTAMP WHERE tenant_id=$1 AND session_id=$2`, tenant, session); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
