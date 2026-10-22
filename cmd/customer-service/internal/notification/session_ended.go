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
	if _, err = tx.Exec(ctx, `SELECT set_config('app.tenant_id',$1,true)`, event.TenantID); err != nil {
		return err
	}
	var status string
	var started, ended *time.Time
	var credit *int64
	var reason *string
	err = tx.QueryRow(ctx, `SELECT s.status, s.actual_start_at, s.actual_end_at, o.reason_code,
    (SELECT SUM(m.billed_ms_total)::bigint FROM live_credit_session_meters m
      WHERE m.tenant_id=s.tenant_id AND m.business_session_id=s.id::text)
   FROM stream_sessions s LEFT JOIN LATERAL (
    SELECT reason_code FROM ai_runtime_terminal_outcomes t WHERE t.tenant_id=s.tenant_id
     AND t.stream_session_id=s.id ORDER BY terminal_at DESC LIMIT 1) o ON true
   WHERE s.tenant_id=$1 AND s.id=$2`, event.TenantID, event.SessionID).Scan(&status, &started, &ended, &reason, &credit)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("session notification identity not found")
	}
	if err != nil {
		return err
	}
	if status != "ended" && status != "failed" && status != "canceled" {
		return errors.New("session notification not terminal yet")
	}
	payload := map[string]any{}
	// Only public, finite labels go to a customer. Provider errors never do.
	labels := map[string]string{"normal_end": "Kết thúc bình thường", "merchant_emergency_end": "Bạn đã dừng phiên", "entitlement_exhausted": "Hết credit live", "pre_live_cancel": "Đã hủy trước khi phát", "execution_failed": "Phiên kết thúc do lỗi hệ thống"}
	if reason != nil {
		if label, ok := labels[*reason]; ok {
			payload["ended_reason"] = label
		}
	}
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
	if err = notifier.enqueueForTenant(ctx, tx, event.TenantID, "session_ended", payload, "session_ended", event.SessionID); err != nil {
		return err
	}

	return nil
}
