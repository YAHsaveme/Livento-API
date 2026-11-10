package usecase

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
)

// ExpiryReminderWindow is how far ahead a lapsing lot is announced.
const ExpiryReminderWindow = 72 * time.Hour

// ExpiryReminderQueue writes the reminder into the email outbox inside the caller's transaction (notification.OutboxNotifier).
// It returns how many recipients have the message queued (already queued counts); 0 means nobody can be told.
type ExpiryReminderQueue interface {
	WalletExpiring(ctx context.Context, tx pgx.Tx, tenantID, day string, payload map[string]any) (int, error)
}

// ExpiryReminderJob emails each workspace at most once a day about lots that lapse within 72 hours. It is best-effort: a
// failure of one workspace is logged (no address, no amount) and the next one is still processed; it never touches a request.
// ponytail: one usage-service call per workspace per pass (interval defaults to 6h); add a bulk "expiring" endpoint if the
// workspace count makes that slow.
type ExpiryReminderJob struct {
	store  repository.ExpiryReminderStore
	wallet domain.WalletReader
	queue  ExpiryReminderQueue
	now    func() time.Time
	logger *slog.Logger
}

func NewExpiryReminderJob(store repository.ExpiryReminderStore, wallet domain.WalletReader, queue ExpiryReminderQueue, logger *slog.Logger) *ExpiryReminderJob {
	return &ExpiryReminderJob{store: store, wallet: wallet, queue: queue, now: time.Now, logger: logger}
}

// Run does a pass now and then every interval until ctx ends.
func (j *ExpiryReminderJob) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		j.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce is one pass over all workspaces; it returns how many reminder emails were queued.
func (j *ExpiryReminderJob) RunOnce(ctx context.Context) (queued int) {
	now := j.now().UTC()
	day := now.Format("2006-01-02")
	after := ""
	for ctx.Err() == nil {
		ids, err := j.store.ExpiryReminderTenants(ctx, after, 100)
		if err != nil {
			j.logger.Warn("expiry reminders: listing workspaces failed", "error_kind", "list_tenants")
			return queued
		}
		for _, id := range ids {
			after = id
			if j.remindOne(ctx, id, day, now) {
				queued++
			}
		}
		if len(ids) < 100 {
			break
		}
	}
	if err := j.store.PurgeExpiryReminders(ctx, now.AddDate(0, 0, -30)); err != nil {
		j.logger.Warn("expiry reminders: purge failed", "error_kind", "purge")
	}
	return queued
}

func (j *ExpiryReminderJob) remindOne(ctx context.Context, tenantID, day string, now time.Time) bool {
	view, err := j.wallet.WalletView(ctx, tenantID)
	if err != nil {
		j.logger.Warn("expiry reminders: wallet unavailable", "error_kind", "wallet_view")
		return false
	}
	lots := expiringLots(view, now)
	if len(lots) == 0 {
		return false
	}
	n, err := j.store.RecordExpiryReminder(ctx, tenantID, day, lots, func(ctx context.Context, tx pgx.Tx, fresh []domain.ExpiringLot) error {
		items := make([]any, 0, len(fresh))
		for _, l := range fresh {
			items = append(items, map[string]any{"kind": l.Kind, "remaining": l.Remaining, "expires_at": l.ExpiresAt.UTC().Format(time.RFC3339)})
		}
		recipients, err := j.queue.WalletExpiring(ctx, tx, tenantID, day, map[string]any{"lots": items})
		if err == nil && recipients == 0 {
			j.logger.Warn("expiry reminders: no recipient, will retry", "error_kind", "no_recipients")
			return repository.ErrNoReminderRecipients
		}
		return err
	})
	if err != nil {
		j.logger.Warn("expiry reminders: could not queue reminder", "error_kind", "record")
		return false
	}
	return n > 0
}

// expiringLots keeps the lots that still hold something and lapse within the window.
func expiringLots(view domain.WalletView, now time.Time) []domain.ExpiringLot {
	var out []domain.ExpiringLot
	for _, k := range []struct {
		kind string
		view domain.WalletKindView
	}{{"photo", view.PhotoUnits}, {"video", view.VideoUnits}, {"live", view.LiveMinutes}} {
		for _, l := range k.view.Lots {
			if l.Remaining > 0 && l.ExpiresAt != nil && l.ExpiresAt.After(now) && !l.ExpiresAt.After(now.Add(ExpiryReminderWindow)) {
				out = append(out, domain.ExpiringLot{Kind: k.kind, Remaining: l.Remaining, ExpiresAt: l.ExpiresAt.UTC()})
			}
		}
	}
	return out
}
