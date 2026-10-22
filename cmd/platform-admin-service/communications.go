package main

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type AdminEmailOutbox struct {
	Pending         *int64              `json:"pending"`
	Sending         *int64              `json:"sending"`
	Sent            *int64              `json:"sent"`
	Dead            *int64              `json:"dead"`
	Cancelled       *int64              `json:"cancelled"`
	OldestPendingAt adminTimestampValue `json:"oldest_pending_at"`
	OldestDeadAt    adminTimestampValue `json:"oldest_dead_at"`
}

type AdminCommunicationsResult struct {
	ContractVersion string           `json:"contract_version"`
	ObservedAt      time.Time        `json:"observed_at"`
	Window          window           `json:"window"`
	TimeZone        string           `json:"time_zone"`
	EmailOutbox     AdminEmailOutbox `json:"email_outbox"`
}

type communicationsReader interface {
	AdminCommunications(context.Context, businessQuery) (AdminCommunicationsResult, error)
}

func (p *pgRepository) AdminCommunications(ctx context.Context, q businessQuery) (AdminCommunicationsResult, error) {
	if q.Search != "" || q.State != "" || q.Plan != "" || q.AccountKind != "" || q.OrganizationKind != "" || q.OperatingScale != "" || q.CustomerID != "" {
		return AdminCommunicationsResult{}, errors.New("communications filters unavailable")
	}
	return businessRead(ctx, p, q, adminCommunications)
}

// Only aggregate counts/minima cross the repository boundary. Counts and oldest
// timestamps both describe CURRENT status among rows CREATED in [from,to).
func adminCommunications(ctx context.Context, tx pgx.Tx, q businessQuery) (AdminCommunicationsResult, error) {
	out := AdminCommunicationsResult{ContractVersion: "1.0", ObservedAt: businessObservedAt(q), Window: window{q.From, q.To}, TimeZone: businessTimeZone}
	// A savepoint permits a truthful unknown response when the safe projection
	// is absent/unreadable, without committing an aborted outer transaction.
	read, err := tx.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer read.Rollback(ctx)
	var pending, sending, sent, dead, cancelled int64
	var oldestPending, oldestDead *time.Time
	err = read.QueryRow(ctx, `SELECT count(*) FILTER(WHERE status='pending'),
 count(*) FILTER(WHERE status='sending'),count(*) FILTER(WHERE status='sent'),
 count(*) FILTER(WHERE status='dead'),count(*) FILTER(WHERE status='cancelled'),
 min(created_at) FILTER(WHERE status='pending'),min(created_at) FILTER(WHERE status='dead')
 FROM public.platform_admin_email_outbox_v1 WHERE created_at >= $1 AND created_at < $2`, q.From, q.To).Scan(&pending, &sending, &sent, &dead, &cancelled, &oldestPending, &oldestDead)
	if err != nil {
		var pgerr *pgconn.PgError
		if !errors.As(err, &pgerr) || (pgerr.Code != "42P01" && pgerr.Code != "42703" && pgerr.Code != "42501") {
			return out, err
		}
		if err := read.Rollback(ctx); err != nil {
			return out, err
		}
		unknown := adminTimestampValue{Availability: "unknown", Reason: "safe_email_outbox_projection_unavailable"}
		out.EmailOutbox.OldestPendingAt, out.EmailOutbox.OldestDeadAt = unknown, unknown
		return out, nil
	}
	if err := read.Commit(ctx); err != nil {
		return out, err
	}
	timestamp := func(value *time.Time) adminTimestampValue {
		reason := "oldest_current_status_in_created_at_window"
		if value == nil {
			reason = "no_matching_status_in_created_at_window"
		}
		return adminTimestampValue{Availability: "available", Reason: reason, Value: value}
	}
	out.EmailOutbox = AdminEmailOutbox{&pending, &sending, &sent, &dead, &cancelled, timestamp(oldestPending), timestamp(oldestDead)}
	return out, nil
}
