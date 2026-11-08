package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	httpdelivery "github.com/livento/livento/cmd/moderation-service/internal/delivery/http"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/cmd/moderation-service/internal/repository"
	"github.com/livento/livento/cmd/moderation-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/httpserver"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	logger.Info("Starting moderation-service", "version", version)
	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := observability.BootstrapTracing(rootCtx, "moderation-service", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	dbCfg := config.LoadDatabaseConfig()
	jwtCfg := config.LoadJWTConfig()
	port := config.GetEnv("PORT", "8010")
	httpCfg := config.LoadHTTPServerConfig()

	dbCtx, cancelDB := context.WithTimeout(context.Background(), 10*time.Second)
	dbPool, err := database.NewPostgresPool(dbCtx, dbCfg)
	cancelDB()
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer database.Close(dbPool)
	redisCtx, cancelRedis := context.WithTimeout(context.Background(), 10*time.Second)
	redisClient, err := database.NewRedisClient(redisCtx, config.LoadRedisConfig())
	cancelRedis()
	if err != nil {
		logger.Error("failed to connect to redis", "error_kind", "redis_connect")
		os.Exit(1)
	}
	defer func() {
		if err := redisClient.Close(); err != nil {
			logger.Warn("failed to close redis client", "error_kind", "redis_close")
		}
	}()

	queueRepo := repository.NewPostgresQueueRepository(dbPool)
	accessRepo := repository.NewPostgresTenantAccessRepository(dbPool)
	chatApprovalHardExpiry := config.GetEnvDuration("MODERATION_CHAT_APPROVAL_HARD_EXPIRY", usecase.DefaultChatApprovalHardExpiry)
	chatApprovalExpiryMargin := config.GetEnvDuration("MODERATION_CHAT_APPROVAL_EXPIRY_MARGIN", usecase.DefaultChatApprovalExpiryMargin)
	queueUsecase := usecase.NewQueueUsecase(queueRepo, accessRepo, usecase.Options{ChatApprovalHardExpiry: chatApprovalHardExpiry, ChatApprovalExpiryMargin: chatApprovalExpiryMargin})
	queueHandler := httpdelivery.NewQueueHandler(queueUsecase, jwtCfg, logger)
	chatGateConsumer, closeChatGate, err := startChatModerationGate(rootCtx, queueRepo, chatApprovalHardExpiry, chatApprovalExpiryMargin, logger)
	if err != nil {
		logger.Error("failed to start chat moderation gate", "error", err)
		os.Exit(1)
	}
	defer closeChatGate()

	rateLimitStore := middleware.NewRedisRateLimitStore(redisClient, httpCfg.RateLimitRedisPrefix)
	r := httpserver.NewBaseRouterWithRateLimitStore(httpCfg, logger, rateLimitStore)
	r.Use(middleware.CurrentWorkspaceMembership(dbPool))

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})

	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := dbPool.Ping(ctx); err != nil {
			http.Error(w, "database not ready", http.StatusServiceUnavailable)
			return
		}
		if err := redisClient.Ping(ctx).Err(); err != nil {
			http.Error(w, "redis not ready", http.StatusServiceUnavailable)
			return
		}
		if chatGateConsumer != nil {
			if err := chatGateConsumer.Ready(); err != nil {
				http.Error(w, "chat moderation consumer not ready", http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("READY"))
	})

	queueHandler.RegisterRoutes(r)

	r.Route("/api/v1", func(r chi.Router) {
		queueHandler.RegisterRoutes(r)
	})

	addr := fmt.Sprintf(":%s", port)
	if err := httpserver.Run(rootCtx, addr, r, logger, httpCfg.ReadHeaderTimeout, httpCfg.ReadTimeout, httpCfg.WriteTimeout, httpCfg.IdleTimeout, 10*time.Second); err != nil {
		logger.Error("server error", "error", err)
		os.Exit(1)
	}
}

func startChatModerationGate(ctx context.Context, repo domain.QueueRepository, chatApprovalHardExpiry, chatApprovalExpiryMargin time.Duration, logger *slog.Logger) (*eventbus.Consumer, func(), error) {
	if !config.GetEnvBool("MODERATION_CHAT_GATE_ENABLED", true) {
		logger.Info("chat moderation gate disabled")
		warnPendingChatApprovals(ctx, repo, logger)
		return nil, func() {}, nil
	}

	rawTopic := strings.TrimSpace(config.GetEnv("MODERATION_CHAT_RAW_TOPIC", domain.TopicChatMessageReceived))
	approvedTopic := strings.TrimSpace(config.GetEnv("MODERATION_CHAT_APPROVED_TOPIC", domain.TopicChatMessageApproved))
	if rawTopic == "" || approvedTopic == "" {
		return nil, nil, errors.New("moderation chat topics must not be empty")
	}
	if rawTopic == approvedTopic {
		return nil, nil, errors.New("raw and approved chat topics must be different")
	}

	kafkaCfg := config.LoadKafkaConfig()
	kafkaCfg.GroupID = config.GetEnv("MODERATION_CHAT_CONSUMER_GROUP_ID", "moderation-chat-gate")
	producer := eventbus.NewProducer(kafkaCfg, logger)
	gate := usecase.NewChatModerationGate(repo, producer, usecase.ChatModerationGateOptions{
		ApprovedTopic: approvedTopic,
	})
	// Manual approvals publish through a durable ledger relay (P0-FB-015), the
	// only publisher besides the automatic gate, using the same approved topic.
	relayCtx, stopRelay := context.WithCancel(ctx)
	relayDone := make(chan struct{})
	if store, ok := repo.(domain.ChatApprovalStore); ok {
		relay := usecase.NewChatApprovalRelay(store, producer, usecase.ChatApprovalRelayOptions{
			ApprovedTopic: approvedTopic,
			HardExpiry:    chatApprovalHardExpiry,
			ExpiryMargin:  chatApprovalExpiryMargin,
			Logger:        logger,
		})
		go func() {
			defer close(relayDone)
			relay.Run(relayCtx, config.GetEnvDuration("MODERATION_CHAT_APPROVAL_RELAY_INTERVAL", 2*time.Second))
		}()
	} else {
		close(relayDone)
	}
	consumer := eventbus.NewConsumer(kafkaCfg, rawTopic, gate.Handle, logger, eventbus.WithPartitionWatch())
	go func() {
		if err := consumer.Start(ctx); err != nil && ctx.Err() == nil {
			logger.Error("chat moderation consumer stopped", "topic", rawTopic, "error", err)
		}
	}()
	logger.Info("chat moderation gate started", "raw_topic", rawTopic, "approved_topic", approvedTopic, "group_id", kafkaCfg.GroupID)

	closeGate := func() {
		stopRelay()
		<-relayDone
		if err := consumer.Close(); err != nil {
			logger.Warn("failed to close chat moderation consumer", "error", err)
		}
		if err := producer.Close(); err != nil {
			logger.Warn("failed to close approved chat publisher", "error", err)
		}
	}
	return consumer, closeGate, nil
}

// warnPendingChatApprovals: the manual-approval relay runs only with the chat
// gate, so pending approvals would not publish while it is disabled.
func warnPendingChatApprovals(ctx context.Context, repo domain.QueueRepository, logger *slog.Logger) {
	counter, ok := repo.(interface {
		CountPendingChatApprovals(context.Context) (int, error)
	})
	if !ok {
		return
	}
	if n, err := counter.CountPendingChatApprovals(ctx); err != nil {
		logger.Warn("could not count pending chat approvals", "error", err)
	} else if n > 0 {
		logger.Warn("chat moderation gate is disabled but manual approvals are pending and will not publish", "pending", n)
	}
}
