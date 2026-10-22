package main

import (
	"context"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/pkg/config"
	"log/slog"
	"time"
)

func startInboxExpiryWorker(ctx context.Context, repo *repository.PostgresRepository, logger *slog.Logger) {
	if !config.GetEnvBool("LIVENTO_NOTIFICATION_INBOX_ENABLED", false) {
		return
	}
	go func() {
		cursor := ""
		for {
			batchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			next, err := repo.ReconcileInboxConnections(batchCtx, cursor)
			cancel()
			if err != nil {
				logger.Error("notification connection reconciliation failed")
			} else {
				cursor = next
			}
			timer := time.NewTimer(time.Minute)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}
