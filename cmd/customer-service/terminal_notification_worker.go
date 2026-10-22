package main

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/customer-service/internal/notification"
	"log/slog"
	"time"
)

func startTerminalNotificationWorker(ctx context.Context, db *pgxpool.Pool, notifier *notification.OutboxNotifier, logger *slog.Logger) {
	go func() {
		for {
			batch, cancel := context.WithTimeout(ctx, 20*time.Second)
			_, err := notification.ReconcileTerminalIntents(batch, db, notifier, 20)
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.Error("terminal notification reconciliation failed")
			}
			timer := time.NewTimer(15 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}
