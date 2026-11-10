package notification

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/pkg/eventbus"
)

type sessionDB interface {
	Begin(context.Context) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// SessionEndedHandler treats Kafka only as a wake-up: identity and rendered facts
// are read from the canonical tenant-bound records, never the event payload.
func SessionEndedHandler(db sessionDB, notifier *OutboxNotifier) eventbus.MessageHandler {
	return func(ctx context.Context, event eventbus.Event) error {
		switch event.EventType {
		case "stream.session.ended", "stream.session.failed", "stream.session.canceled", "stream.session.emergency_stopped":
		default:
			return nil
		}
		if _, err := uuid.Parse(event.TenantID); err != nil {
			return errors.New("invalid session notification tenant")
		}
		if _, err := uuid.Parse(event.SessionID); err != nil {
			return errors.New("invalid session notification session")
		}
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err = enqueueSessionEnded(ctx, tx, notifier, event); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
}

func enqueueSessionEnded(ctx context.Context, tx pgx.Tx, notifier *OutboxNotifier, event eventbus.Event) error {
	var err error
	if _, err = tx.Exec(ctx, `SELECT set_config('app.tenant_id',$1,true),set_config('app.current_tenant',$1,true)`, event.TenantID); err != nil {
		return err
	}
	var status string
	var started, ended *time.Time
	var credit *int64
	var creditFinal bool
	var reason *string
	var failure *string
	var title string
	var channel *string
	err = tx.QueryRow(ctx, `SELECT s.status, s.actual_start_at, COALESCE(s.actual_end_at,o.terminal_at), o.reason_code, o.failure_class, s.title, pc.account_name,
    (SELECT SUM(m.billed_ms_total)::bigint FROM live_credit_session_meters m
      WHERE m.tenant_id=s.tenant_id AND m.business_session_id=s.id::text),
    COALESCE((SELECT bool_and(m.finalized_at IS NOT NULL AND NOT m.needs_settle)
      FROM live_credit_session_meters m WHERE m.tenant_id=s.tenant_id AND m.business_session_id=s.id::text),false)
   FROM stream_sessions s LEFT JOIN LATERAL (
    SELECT reason_code,failure_class,terminal_at FROM ai_runtime_terminal_outcomes t WHERE t.tenant_id=s.tenant_id
     AND t.stream_session_id=s.id ORDER BY terminal_at DESC LIMIT 1) o ON true
   LEFT JOIN platform_connections pc ON pc.tenant_id=s.tenant_id AND pc.id=s.platform_connection_id
   WHERE s.tenant_id=$1 AND s.id=$2`, event.TenantID, event.SessionID).Scan(&status, &started, &ended, &reason, &failure, &title, &channel, &credit, &creditFinal)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("session notification identity not found")
	}
	if err != nil {
		return err
	}
	if status != "ended" && status != "failed" && status != "canceled" {
		return errors.New("session notification not terminal yet")
	}
	outcome := sessionOutcome(status, started != nil, reason)
	payload := map[string]any{"outcome": outcome, "session_id": event.SessionID, "session_title": title, "went_live": started != nil}
	if channel != nil {
		payload["channel_name"] = *channel
	}
	if outcome == "failed_to_start" || outcome == "interrupted" {
		payload["failure_label"] = publicFailure(failure)
		if reason != nil && *reason == "entitlement_exhausted" {
			payload["failure_label"] = "Phút live hiện không đủ để bắt đầu phiên. Hãy mua thêm phút live rồi tạo lại."
		}
	}
	payload["credit_finalized"] = creditFinal
	if ended != nil {
		payload["ended_at"] = ended.UTC().Format(time.RFC3339)
	}
	if started != nil && ended != nil && !ended.Before(*started) {
		payload["duration_ms"] = ended.Sub(*started).Milliseconds()
	}
	if credit != nil {
		payload["credit_used_ms"] = *credit
	}
	// Stable session+recipient identity also deduplicates different terminal events.
	if _, err = notifier.enqueueForTenant(ctx, tx, event.TenantID, "session_ended", payload, "session_ended", event.SessionID); err != nil {
		return err
	}

	return nil
}
