package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/notification"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
)

// startExpiryReminders runs the 72-hour wallet expiry reminder. OFF unless LIVENTO_EXPIRY_REMINDERS_ENABLED=true; it also
// needs the usage-service wallet reader (the same one GET /wallet uses). Reminders are queued in the email outbox, so they
// are only delivered while EMAIL_OUTBOX_ENABLED=true.
func startExpiryReminders(ctx context.Context, repo *repository.PostgresRepository, wallet domain.WalletReader, walletConfigured bool, logger *slog.Logger) {
	if !config.GetEnvBool("LIVENTO_EXPIRY_REMINDERS_ENABLED", false) {
		return
	}
	if !walletConfigured {
		logger.Warn("expiry reminders enabled but USAGE_SERVICE_URL / LIVE_CREDIT_INTERNAL_SECRET are not set: skipped")
		return
	}
	interval := config.GetEnvDuration("LIVENTO_EXPIRY_REMINDERS_INTERVAL", 6*time.Hour)
	if interval < time.Minute {
		interval = time.Minute
	}
	job := usecase.NewExpiryReminderJob(repo, wallet,
		notification.NewOutboxNotifier(repo, config.GetEnvBool(domain.EnvEmailOutboxIncludeAdmins, false)), logger)
	go job.Run(ctx, interval)
	logger.Info("wallet expiry reminders are enabled", "interval", interval.String())
}
