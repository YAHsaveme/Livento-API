package repository

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// EmailOutbox is the durable system-email queue. It is a narrow port next to Repository: only the
// outbox worker and the settlement notifier need it, and a test double should not have to implement
// fifty unrelated methods to stand in for it.
type EmailOutbox interface {
	// Enqueue writes one message inside the caller's transaction, so the queue row commits with the
	// business change or not at all.
	Enqueue(ctx context.Context, tx pgx.Tx, email domain.NewSystemEmail) error
	// LookupRecipients resolves who should hear about a tenant-level event.
	LookupRecipients(ctx context.Context, tx pgx.Tx, tenantID string, includeAdmins bool) ([]domain.EmailRecipient, error)
	// ReclaimExpiredLeases returns rows of dead workers to pending (delivery is at-least-once).
	ReclaimExpiredLeases(ctx context.Context, now time.Time) (int64, error)
	// ClaimDueEmails leases up to limit due rows to this worker.
	ClaimDueEmails(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]domain.SystemEmail, error)
	// IsClaimValid checks that the message is still leased to this worker before sending. If a
	// cancellation occurred while the batch was in memory, this prevents the email from being sent.
	IsClaimValid(ctx context.Context, id string, claimToken int) (bool, error)
	// MarkSent and MarkAttempt take the claim token (the attempt count the claim returned) and report
	// whether the row was still theirs. False means somebody else owns it now — most often a data
	// deletion that cancelled it — and the caller must leave it alone.
	MarkSent(ctx context.Context, id string, claimToken int, now time.Time) (bool, error)
	MarkAttempt(ctx context.Context, id string, claimToken int, dead bool, next time.Time, lastError string) (bool, error)
	// CancelForRecipient stops everything still queued for one person.
	CancelForRecipient(ctx context.Context, recipientUserID, toEmail string) (int64, error)
	// DeleteTerminalBefore applies the PII retention window to finished rows.
	DeleteTerminalBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

const emailColumns = `id, COALESCE(tenant_id::text, ''), COALESCE(recipient_user_id::text, ''), to_email,
	template, locale, payload, dedupe_key, status, attempts, next_attempt_at, locked_until,
	COALESCE(last_error, ''), created_at, sent_at`

// Enqueue records the intent to send. A repeated dedupe key is a replayed event, not an error the
// caller should roll back: the same webhook delivered twice must not fail the settlement.
func (r *PostgresRepository) Enqueue(ctx context.Context, tx pgx.Tx, email domain.NewSystemEmail) error {
	var tenantID, recipientUserID any
	if email.TenantID != "" {
		tenantID = email.TenantID
	}
	if email.RecipientUserID != "" {
		recipientUserID = email.RecipientUserID
	}
	// A nil map marshals to JSON null, which the table's object check rejects. An empty payload is a
	// legitimate message (a template that needs no data), so normalise it here rather than making every
	// caller remember.
	if email.Payload == nil {
		email.Payload = map[string]any{}
	}
	payload, err := json.Marshal(email.Payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO email_outbox (tenant_id, recipient_user_id, to_email, template, payload, dedupe_key)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (dedupe_key) DO NOTHING`,
		tenantID, recipientUserID, email.ToEmail, email.Template, payload, email.DedupeKey)
	return err
}

// LookupRecipients answers "who is allowed to hear about this tenant's money". The owner always is;
// admins only when the deployment says so. Inactive accounts and blank addresses are skipped, so the
// worker never queues a message nobody can receive.
func (r *PostgresRepository) LookupRecipients(ctx context.Context, tx pgx.Tx, tenantID string, includeAdmins bool) ([]domain.EmailRecipient, error) {
	rows, err := tx.Query(ctx, `
		SELECT tm.user_id::text, u.email, tm.role
		FROM tenant_members tm
		JOIN users u ON u.id = tm.user_id
		WHERE tm.tenant_id = $1
		  AND u.is_active
		  AND btrim(u.email) <> ''
		  AND (tm.role = 'owner' OR ($2 AND tm.role = 'admin'))
		ORDER BY tm.role, tm.joined_at, tm.user_id`, tenantID, includeAdmins)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	recipients := make([]domain.EmailRecipient, 0, 2)
	for rows.Next() {
		var recipient domain.EmailRecipient
		if err := rows.Scan(&recipient.UserID, &recipient.Email, &recipient.Role); err != nil {
			return nil, err
		}
		recipients = append(recipients, recipient)
	}
	return recipients, rows.Err()
}

// ReclaimExpiredLeases is the crash recovery half of at-least-once: a process that died after SMTP
// accepted the message leaves a 'sending' row whose lease lapses, and this puts it back to pending to
// be sent again. A rare duplicate is the accepted price of never losing a notification.
func (r *PostgresRepository) ReclaimExpiredLeases(ctx context.Context, now time.Time) (int64, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE email_outbox
		SET status = 'pending', locked_until = NULL
		WHERE status = 'sending' AND locked_until <= $1`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ClaimDueEmails leases the next due messages. FOR UPDATE SKIP LOCKED is what makes two workers safe:
// each walks past the rows the other holds instead of blocking on them.
func (r *PostgresRepository) ClaimDueEmails(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]domain.SystemEmail, error) {
	rows, err := r.db.Query(ctx, `
		UPDATE email_outbox
		SET status = 'sending', attempts = attempts + 1, locked_until = $2
		WHERE id IN (
			SELECT id FROM email_outbox
			WHERE status = 'pending' AND next_attempt_at <= $1
			ORDER BY next_attempt_at, created_at
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+emailColumns, now, now.Add(lease), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	claimed := make([]domain.SystemEmail, 0, limit)
	for rows.Next() {
		email, err := scanSystemEmail(rows)
		if err != nil {
			return nil, err
		}
		claimed = append(claimed, *email)
	}
	return claimed, rows.Err()
}

// IsClaimValid checks that the row is still locked by this worker. If a recipient cancellation
// occurred while a batch was held in memory, this check stops the message before SMTP is called.
func (r *PostgresRepository) IsClaimValid(ctx context.Context, id string, claimToken int) (bool, error) {
	var exists bool
	err := r.db.QueryRow(ctx, `
		WITH eligibility AS (
			SELECT e.id, (e.tenant_id IS NULL OR (e.recipient_user_id IS NULL AND (left(e.template,11)='media_team_' OR left(e.template,14)='feedback_team_')) OR EXISTS (
				SELECT 1 FROM tenant_members m JOIN users u ON u.id=m.user_id
				WHERE m.tenant_id=e.tenant_id AND m.user_id=e.recipient_user_id
				AND m.role IN ('owner','admin') AND u.is_active
			)) AS allowed
			FROM email_outbox e WHERE e.id=$1 AND e.status='sending' AND e.attempts=$2
		), cancelled AS (
			UPDATE email_outbox e SET status='cancelled', locked_until=NULL
			FROM eligibility v WHERE e.id=v.id AND NOT v.allowed RETURNING e.id
		)
		SELECT EXISTS (
			SELECT 1 FROM eligibility WHERE allowed
		)`, id, claimToken).Scan(&exists)
	if err != nil {
		return false, err
	}
	return exists, nil
}

// MarkSent resolves a claimed message. The attempt count is the lease token: a worker whose lease
// lapsed, was reclaimed and re-claimed by somebody else no longer matches, so it cannot mark a row it
// no longer owns as delivered.
func (r *PostgresRepository) MarkSent(ctx context.Context, id string, claimToken int, now time.Time) (bool, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE email_outbox
		SET status = 'sent', sent_at = $3, locked_until = NULL, last_error = NULL
		WHERE id = $1 AND status = 'sending' AND attempts = $2`, id, claimToken, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// MarkAttempt records a failed send: back to pending with the next backoff, or dead once the attempts
// are spent. Same fence as MarkSent.
func (r *PostgresRepository) MarkAttempt(ctx context.Context, id string, claimToken int, dead bool, next time.Time, lastError string) (bool, error) {
	status := string(domain.SystemEmailPending)
	if dead {
		status = string(domain.SystemEmailDead)
	}
	tag, err := r.db.Exec(ctx, `
		UPDATE email_outbox
		SET status = $3, next_attempt_at = $4, locked_until = NULL, last_error = $5
		WHERE id = $1 AND status = 'sending' AND attempts = $2`,
		id, claimToken, status, next, truncate(lastError, 500))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// CancelForRecipient stops every email still queued for one person. A row the worker is holding right
// now also turns cancelled: the worker's later result write will not match the fence, so it neither
// resurrects the row nor sends a second time. Mail already accepted by SMTP cannot be recalled; this
// promises only that no further message goes out.
func (r *PostgresRepository) CancelForRecipient(ctx context.Context, recipientUserID, toEmail string) (int64, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE email_outbox
		SET status = 'cancelled', locked_until = NULL
		WHERE status IN ('pending', 'sending')
		  AND (($1 <> '' AND recipient_user_id = $1::uuid) OR ($2 <> '' AND lower(to_email) = lower($2)))`,
		recipientUserID, strings.TrimSpace(toEmail))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// DeleteTerminalBefore enforces the retention window on finished rows: the addresses and payloads of
// sent, dead and cancelled emails are personal data with no further use. Rows that are still pending
// or in flight are never touched.
func (r *PostgresRepository) DeleteTerminalBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := r.db.Exec(ctx, `
		DELETE FROM email_outbox
		WHERE status IN ('sent', 'dead', 'cancelled') AND created_at < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func scanSystemEmail(row pgx.Row) (*domain.SystemEmail, error) {
	var email domain.SystemEmail
	var payload []byte
	if err := row.Scan(&email.ID, &email.TenantID, &email.RecipientUserID, &email.ToEmail, &email.Template,
		&email.Locale, &payload, &email.DedupeKey, &email.Status, &email.Attempts, &email.NextAttemptAt,
		&email.LockedUntil, &email.LastError, &email.CreatedAt, &email.SentAt); err != nil {
		return nil, err
	}
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &email.Payload); err != nil {
			return nil, err
		}
	}
	return &email, nil
}

// truncate caps a stored error message by rune count, preserving valid UTF-8. Slicing raw bytes
// could cut a multi-byte sequence and fail the PostgreSQL write with an invalid byte sequence error.
func truncate(value string, limit int) string {
	value = strings.ToValidUTF8(value, "�")
	value = strings.ReplaceAll(value, "\x00", "")
	value = strings.TrimSpace(value)
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(value) <= limit {
		return value
	}
	count := 0
	for index := range value {
		if count == limit {
			return value[:index]
		}
		count++
	}
	return value
}

var _ EmailOutbox = (*PostgresRepository)(nil)
