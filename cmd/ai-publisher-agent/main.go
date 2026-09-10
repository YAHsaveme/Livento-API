package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/observability"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	logger.Info("Starting ai-publisher-agent")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopTracing, err := observability.BootstrapTracing(ctx, "ai-publisher-agent", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	kafkaCfg := config.LoadKafkaConfig()

	// Configuration for LiveKit
	lkHost := resolvePublisherLiveKitURL(os.Getenv("LIVEKIT_WS_URL"), os.Getenv("LIVEKIT_HOST"))
	lkKey := strings.TrimSpace(os.Getenv("LIVEKIT_API_KEY"))
	lkSecret := strings.TrimSpace(os.Getenv("LIVEKIT_API_SECRET"))
	if lkHost == "" || lkKey == "" || lkSecret == "" {
		logger.Error("LIVEKIT_HOST, LIVEKIT_API_KEY and LIVEKIT_API_SECRET are required")
		os.Exit(1)
	}

	// activePublishers maps sessionID to their publisher
	activePublishers := make(map[string]*SessionPublisher)
	var publishersMu sync.Mutex

	handler := func(ctx context.Context, msg eventbus.Event) error {
		logger.Info("Received message", "type", msg.EventType)

		sessionID := sessionIDFromEvent(msg)
		if sessionID == "" {
			logger.Warn("stream lifecycle event is missing session_id", "event_id", msg.EventID, "event_type", msg.EventType)
			return nil
		}

		switch msg.EventType {
		case "stream.session.started", "stream.session.ready":
			publishersMu.Lock()
			defer publishersMu.Unlock()
			if _, exists := activePublishers[sessionID]; exists {
				return nil
			}

			roomName := fmt.Sprintf("livento-stream-%s", sessionID)
			pub, err := NewSessionPublisher(
				ctx, sessionID, roomName, lkHost, lkKey, lkSecret,
				config.GetEnvDuration("AI_PUBLISHER_CONNECT_TIMEOUT", 15*time.Second), logger,
			)
			if err != nil {
				logger.Error("failed to create publisher", "session", sessionID, "error", err)
				return nil
			}
			activePublishers[sessionID] = pub

			// In a full implementation, we would start a goroutine here that polls the Timeline API
			// and calls downloadAndTranscodeToOgg and pub.PlayOggFile when a new audio segment is found.
			// go monitorTimeline(pub)
			logger.Info("Started publisher for session", "session", sessionID)

		case "stream.session.ended", "stream.session.canceled", "stream.session.failed", "stream.session.emergency_stopped":
			publishersMu.Lock()
			defer publishersMu.Unlock()
			if pub, exists := activePublishers[sessionID]; exists {
				pub.Close()
				delete(activePublishers, sessionID)
				logger.Info("Stopped publisher for session", "session", sessionID)
			}
		}

		return nil
	}

	topics := loadPublisherTopics()
	consumers := make([]*eventbus.Consumer, 0, len(topics))
	for _, topic := range topics {
		topicConfig := kafkaCfg
		topicConfig.GroupID = publisherGroupID(topic)
		consumer := eventbus.NewConsumer(topicConfig, topic, handler, logger)
		consumers = append(consumers, consumer)
		go func(topic string, consumer *eventbus.Consumer) {
			if err := consumer.Start(ctx); err != nil && ctx.Err() == nil {
				logger.Error("AI Publisher Agent consumer stopped", "topic", topic, "error", err)
			}
		}(topic, consumer)
	}

	// Graceful shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	logger.Info("Shutting down ai-publisher-agent...")
	cancel()

	publishersMu.Lock()
	for _, pub := range activePublishers {
		pub.Close()
	}
	publishersMu.Unlock()

	for _, consumer := range consumers {
		if err := consumer.Close(); err != nil {
			logger.Error("Error closing consumer", "error", err)
		}
	}
}
