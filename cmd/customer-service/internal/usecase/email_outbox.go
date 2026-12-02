package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/notification"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/pkg/mailer"
)

// emailBackoff is the retry schedule for a transient send failure. After the last step the message
// stops being retried and is marked dead; the schedule is deliberately short at the start (an SMTP
// hiccup clears in seconds) and long at the end (an outage should not spin).
var emailBackoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 6 * time.Hour}

// EmailOutboxConfig are the worker's knobs. Defaults are applied in NewEmailOutboxWorker.
type EmailOutboxConfig struct {
	Interval      time.Duration // tick of the sending worker
	Lease         time.Duration // how long one worker owns a claimed message
	SendTimeout   time.Duration // deadline of a single SMTP send
	MaxAttempts   int           // attempts before a message is dead
	MaxPerTick    int           // messages claimed per pass
	RetentionDays int           // how long finished rows keep their address and payload
	// ReceiptAttachments is the send-time hook for receipt messages (OC3 ADR-005): it re-checks the receipt and the
	// recipient and returns the stored PDF. Without it receipt messages are never sent.
	ReceiptAttachments func(ctx context.Context, email domain.SystemEmail) (filename string, pdf []byte, ok bool, err error)
}

// EmailOutboxWorker sends the queued system email.
type EmailOutboxWorker struct {
	outbox  repository.EmailOutbox
	sender  EmailSender
	config  EmailOutboxConfig
	now     func() time.Time
	onRetry func()
}

// EmailSender is the narrow slice of the mailer the worker needs. It matches pkg/mailer.ContextMailer,
// and is declared here so a test can stand in for SMTP without opening a socket.
type EmailSender interface {
	SendEmailContext(ctx context.Context, to []string, subject string, body string) error
}

// NewEmailOutboxWorker applies the defaults and returns the worker.
func NewEmailOutboxWorker(outbox repository.EmailOutbox, sender EmailSender, config EmailOutboxConfig) *EmailOutboxWorker {
	if config.Interval <= 0 {
		config.Interval = 15 * time.Second
	}
	if config.Lease <= 0 {
		config.Lease = 2 * time.Minute
	}
	if config.SendTimeout <= 0 {
		config.SendTimeout = 30 * time.Second
	}
	if config.MaxAttempts <= 0 {
		config.MaxAttempts = len(emailBackoff) + 1
	}
	if config.MaxPerTick <= 0 {
		config.MaxPerTick = 20
	}
	if config.RetentionDays <= 0 {
		config.RetentionDays = 30
	}
	// A lease covering a sequential batch must cover all sends in the batch plus buffer,
	// so items later in the batch do not expire before the worker reaches them.
	minLease := time.Duration(config.MaxPerTick)*config.SendTimeout + 30*time.Second
	if config.Lease < minLease {
		config.Lease = minLease
	}
	return &EmailOutboxWorker{outbox: outbox, sender: sender, config: config, now: time.Now}
}

// Run sends queued email until ctx ends. A pass runs immediately, so a message queued just before the
// worker started does not wait a whole tick. Every step is idempotent: a crash is recovered by the
// lease, not by remembering where it stopped.
func (w *EmailOutboxWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.config.Interval)
	defer ticker.Stop()
	for {
		w.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce is one pass: recover dead workers, claim what is due, send it, then apply retention.
func (w *EmailOutboxWorker) RunOnce(ctx context.Context) {
	now := w.now().UTC()

	reclaimed, err := w.outbox.ReclaimExpiredLeases(ctx, now)
	if err != nil {
		slog.Warn("email outbox lease sweep failed", "error_kind", "reclaim_leases")
	} else if reclaimed > 0 {
		slog.Warn("email outbox reclaimed messages from an interrupted worker", "count", reclaimed)
	}

	claimed, err := w.outbox.ClaimDueEmails(ctx, now, w.config.Lease, w.config.MaxPerTick)
	if err != nil {
		slog.Warn("email outbox claim failed", "error_kind", "claim_due")
		return
	}
	for _, email := range claimed {
		if ctx.Err() != nil {
			return
		}
		w.send(ctx, email)
	}

	w.applyRetention(ctx, now)
}

// send delivers one claimed message and records the outcome. A failure here never reaches the caller:
// a system email must not be able to break the business that queued it.
func (w *EmailOutboxWorker) send(ctx context.Context, email domain.SystemEmail) {
	// Re-verify that the message is still leased to us before transmitting over SMTP.
	// If a user cancellation or data deletion occurred while earlier items in the batch
	// were being processed, this prevents the email from being sent.
	valid, err := w.outbox.IsClaimValid(ctx, email.ID, email.Attempts)
	if err != nil {
		slog.Warn("email outbox could not verify claim validity before send", "id", email.ID, "error", err)
		return
	}
	if !valid {
		slog.Info("email outbox skipped send for cancelled or reclaimed message", "id", email.ID)
		return
	}

	// Receipt messages carry the stored PDF and are re-checked at send time: the receipt must be issued and intact and
	// the recipient still eligible. Otherwise the row is closed (never sent) with the reason.
	var attachment *mailer.Attachment
	if IsReceiptTemplate(email.Template) {
		if w.config.ReceiptAttachments == nil {
			w.recordAttempt(ctx, email, true, "receipt_attachment_unavailable")
			return
		}
		name, pdf, ok, err := w.config.ReceiptAttachments(ctx, email)
		if err != nil {
			w.recordAttempt(ctx, email, false, "receipt_lookup_failed")
			return
		}
		if !ok {
			w.recordAttempt(ctx, email, true, "receipt_recipient_ineligible")
			return
		}
		attachment = &mailer.Attachment{Filename: name, ContentType: "application/pdf", Data: pdf}
	}

	subject, body, plain, err := renderQueuedEmail(email)
	if err != nil {
		// A message that cannot be rendered will never render. Retrying wastes attempts and hides the
		// real problem, so it is recorded as a permanent failure.
		w.recordAttempt(ctx, email, true, fmt.Sprintf("render_failed: %v", err))
		return
	}

	// The row id becomes the Message-ID: a redelivery after an ambiguous failure carries the same one.
	baseCtx := mailer.WithPlainText(mailer.WithMessageID(ctx, email.ID), plain)
	if attachment != nil {
		baseCtx = mailer.WithAttachment(baseCtx, *attachment)
	}
	sendCtx, cancel := context.WithTimeout(baseCtx, w.config.SendTimeout)
	defer cancel()
	if err := w.sender.SendEmailContext(sendCtx, []string{email.ToEmail}, subject, body); err != nil {
		w.recordAttempt(ctx, email, false, sendFailureReason(err))
		return
	}

	updated, err := w.outbox.MarkSent(ctx, email.ID, email.Attempts, w.now().UTC())
	if err != nil {
		slog.Error("email outbox sent message via SMTP but failed to record status in database",
			"id", email.ID, "error", err)
		return
	}
	if !updated {
		// The row stopped being ours while we were sending: most likely a data-deletion request
		// cancelled it. The message is already gone (SMTP cannot recall it), and the row must stay as
		// the operator asked, so nothing else is written.
		slog.Info("email outbox kept a cancelled message cancelled", "id", email.ID)
	}
}

func (w *EmailOutboxWorker) recordAttempt(ctx context.Context, email domain.SystemEmail, permanent bool, reason string) {
	dead := permanent || email.Attempts >= w.config.MaxAttempts
	next := w.now().UTC().Add(backoffFor(email.Attempts))
	if dead {
		next = w.now().UTC()
	}
	updated, err := w.outbox.MarkAttempt(ctx, email.ID, email.Attempts, dead, next, reason)
	if err != nil {
		slog.Warn("email outbox could not record a failed send", "id", email.ID, "error_kind", "mark_attempt", "error", err)
		return
	}
	if !updated {
		slog.Info("email outbox kept a cancelled message cancelled", "id", email.ID)
		return
	}
	if dead {
		slog.Error("email outbox gave up on a message", "id", email.ID, "attempts", email.Attempts, "reason", reason)
		return
	}
	slog.Warn("email outbox will retry a message", "id", email.ID, "attempts", email.Attempts, "reason", reason)
	if w.onRetry != nil {
		w.onRetry()
	}
}

// applyRetention deletes the finished rows whose window has passed. Addresses and payloads are
// personal data with no further use once the message is resolved.
func (w *EmailOutboxWorker) applyRetention(ctx context.Context, now time.Time) {
	cutoff := now.AddDate(0, 0, -w.config.RetentionDays)
	deleted, err := w.outbox.DeleteTerminalBefore(ctx, cutoff)
	if err != nil {
		slog.Warn("email outbox retention failed", "error_kind", "retention")
		return
	}
	if deleted > 0 {
		slog.Info("email outbox retention removed finished messages", "count", deleted)
	}
}

// renderQueuedEmail turns a stored message into what SMTP receives. Rendering is deferred to send
// time rather than done when the row was written, so a template fix reaches messages that are still
// queued.
func renderQueuedEmail(email domain.SystemEmail) (subject, body, plain string, err error) {
	return notification.RenderMessage(email.Template, email.Payload)
}

// backoffFor returns the delay after the given number of failed attempts (the attempt count already
// includes the send that just failed).
func backoffFor(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > len(emailBackoff) {
		attempts = len(emailBackoff)
	}
	return emailBackoff[attempts-1]
}

// sendFailureReason classifies a send error without copying SMTP text into the database. The stored
// value is a short, stable label: the raw error can echo the recipient address or the server banner.
func sendFailureReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "smtp_timeout"
	case errors.Is(err, context.Canceled):
		return "smtp_cancelled"
	default:
		return "smtp_error"
	}
}
