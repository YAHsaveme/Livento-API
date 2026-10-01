package repository

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// goLiveLockSlots bounds the dedicated lock connections a replica may hold at
// once; they live outside the application pool (see WithGoLiveLock).
var goLiveLockSlots = make(chan struct{}, 8)

// WithGoLiveLock serializes GoLive for one session across stream-service
// replicas (P0-FB-010 F2). It takes only an advisory lock, never a row lock:
// the READY -> LIVE transition inside operation locks the session row on its
// own connection and must not wait on this one.
//
// The lock is session-level on a dedicated connection opened OUTSIDE the pool.
// Holding a pool connection here (the previous transaction-level design) let N
// concurrent GoLives take N pool connections and then wait for an (N+1)th for
// operation's own repository calls, a self-deadlock at any small MaxConns.
// Closing the connection ends the session and releases the lock, so release is
// guaranteed on every path (return, error, panic, cancelled context).
func (r *postgresStreamRepo) WithGoLiveLock(ctx context.Context, tenantID, sessionID string, operation func() error) error {
	return r.withDedicatedAdvisoryLock(ctx, goLiveLockSlots, tenantID+":"+sessionID+":golive", func(*pgx.Conn) error { return operation() })
}

// egressStartLockSlots is separate from goLiveLockSlots so a GoLive holder that starts an
// egress cannot wait on its own slot pool.
var egressStartLockSlots = make(chan struct{}, 8)

// withDedicatedAdvisoryLock holds a session-level advisory lock on a connection opened outside
// the pool for the duration of operation; closing the connection releases it on every path.
func (r *postgresStreamRepo) withDedicatedAdvisoryLock(ctx context.Context, slots chan struct{}, key string, operation func(conn *pgx.Conn) error) error {
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	conn, err := pgx.ConnectConfig(ctx, r.db.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer func() {
		// Bounded: a black-holed peer must not pin one of the 8 slots forever.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = conn.Close(cctx)
	}()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
		return err
	}
	return operation(conn)
}
