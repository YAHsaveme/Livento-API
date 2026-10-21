package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/customer-service/internal/notification"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/eventbus"
)

func startSessionEmailConsumers(ctx context.Context, db *pgxpool.Pool, repo *repository.PostgresRepository, logger *slog.Logger) {
	handler := notification.SessionEndedHandler(db, notification.NewOutboxNotifier(repo, config.GetEnvBool("EMAIL_OUTBOX_INCLUDE_ADMINS", false)))
	for _, topic := range []string{"stream.session.ended", "stream.session.failed", "stream.session.canceled", "stream.session.emergency_stopped"} {
		go func(topic string) {
			cfg := config.LoadKafkaConfig()
			cfg.GroupID = "customer-session-email-v1-" + topic
			for ctx.Err() == nil {
				consumer := eventbus.NewConsumer(cfg, topic, handler, logger, eventbus.WithPartitionWatch(), eventbus.WithStartAtLatest())
				err := consumer.Start(ctx)
				_ = consumer.Close()
				if ctx.Err() != nil {
					return
				}
				logger.Error("session email consumer stopped; restarting", "topic", topic, "failed", err != nil)
				timer := time.NewTimer(5 * time.Second)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}(topic)
	}
}
