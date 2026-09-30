package repository

import "context"

// WithGoLiveLock serializes GoLive for one session across stream-service
// replicas (P0-FB-010 F2). It takes only an advisory lock, never a row lock:
// the READY -> LIVE transition inside operation locks the session row on its
// own connection and must not wait on this one.
func (r *postgresStreamRepo) WithGoLiveLock(ctx context.Context, tenantID, sessionID string, operation func() error) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, tenantID+":"+sessionID+":golive"); err != nil {
		return err
	}
	return operation()
}
