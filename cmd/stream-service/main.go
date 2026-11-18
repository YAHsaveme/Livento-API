package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	streamconfig "github.com/livento/livento/cmd/stream-service/internal/config"
	httpdelivery "github.com/livento/livento/cmd/stream-service/internal/delivery/http"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/engine"
	"github.com/livento/livento/cmd/stream-service/internal/playback"
	"github.com/livento/livento/cmd/stream-service/internal/repository"
	"github.com/livento/livento/cmd/stream-service/internal/scheduler"
	"github.com/livento/livento/cmd/stream-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/httpserver"
	"github.com/livento/livento/pkg/livekit"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"
	storagepkg "github.com/livento/livento/pkg/storage"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := observability.BootstrapTracing(rootCtx, "stream-service", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	logger.Info("starting stream-service", "version", version)

	dbCfg := config.LoadDatabaseConfig()
	jwtCfg := config.LoadJWTConfig()
	streamCfg := streamconfig.LoadStreamConfig()
	port := config.GetEnv("PORT", "8004")

	dbCtx, cancelDB := context.WithTimeout(rootCtx, 10*time.Second)
	dbPool, err := database.NewPostgresPool(dbCtx, dbCfg)
	cancelDB()
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer database.Close(dbPool)

	streamRepo := repository.NewPostgresStreamRepository(dbPool)
	aiRuntimeRoomResolver := repository.NewPostgresAIRuntimeRoomResolver(dbPool)
	assetRepo := repository.NewPostgresAssetRepository(dbPool)
	chatRepo := repository.NewPostgresChatSimulatorRepository(dbPool)
	publisher, closePublisher := buildSessionEventPublisher(logger)
	defer closePublisher()

	// Init LiveKit Engine
	liveKitHost := strings.TrimSpace(os.Getenv("LIVEKIT_HOST"))
	liveKitAPIKey := strings.TrimSpace(os.Getenv("LIVEKIT_API_KEY"))
	liveKitAPISecret := strings.TrimSpace(os.Getenv("LIVEKIT_API_SECRET"))
	if liveKitHost == "" || liveKitAPIKey == "" || liveKitAPISecret == "" {
		logger.Error("LIVEKIT_HOST, LIVEKIT_API_KEY and LIVEKIT_API_SECRET are required")
		os.Exit(1)
	}
	lkCfg := livekit.Config{
		Host:      liveKitHost,
		APIKey:    liveKitAPIKey,
		APISecret: liveKitAPISecret,
		Timeout:   config.GetEnvDuration("LIVEKIT_TIMEOUT", 10*time.Second),
	}
	var streamEngine domain.StreamEngine
	var lkClient *livekit.Client
	if client, err := livekit.NewClient(lkCfg); err == nil {
		lkClient = client
		streamEngine = engine.NewLiveKitStreamEngine(lkClient, aiRuntimeRoomResolver)
		logger.Info("livekit engine initialized")
	} else {
		logger.Warn("failed to init livekit client, running without stream engine", "error", err)
	}

	// P0-FB-010: media join (inert unless P0_MEDIA_JOIN_ENABLED=true).
	mediaRepo := repository.NewPostgresP0MediaRepository(dbPool).WithIntervalObservations(config.GetEnvBool("LIVENTO_FAILURE_SUPERVISOR_ENABLED", false))
	mediaPlatform := usecase.NewMediaPlatformClient(
		config.GetEnv("PLATFORM_CONNECTOR_INTERNAL_URL", "http://platform-connector-service:8005"),
		config.GetEnv("PLATFORM_CONNECTOR_INTERNAL_SECRET", ""),
		config.GetEnvDuration("PLATFORM_CONNECTOR_INTERNAL_TIMEOUT", 5*time.Second),
	)
	mediaRuntime := usecase.NewMediaRuntimeClient(
		config.GetEnv("AI_CONNECTOR_INTERNAL_URL", "http://ai-connector-service:8006"),
		resolveAIConnectorInternalSecret(),
		config.GetEnvDuration("AI_CONNECTOR_INTERNAL_TIMEOUT", 5*time.Second),
	)
	p0MediaJoin := buildP0MediaJoin(logger, p0MediaJoinConfig(liveKitHost),
		usecase.P0MediaJoinDeps{Repo: mediaRepo, Platform: mediaPlatform, Runtime: mediaRuntime, Sessions: streamRepo}, lkClient)
	var mediaGate domain.MediaGoLiveGate
	if p0MediaJoin != nil {
		mediaGate = p0MediaJoin
	}

	if executioncontract.RescueCommandsEnabled() {
		if err := executioncontract.ValidateProbeTiming(executioncontract.ProbeTimingFromEnv()); err != nil {
			logger.Error("invalid rescue probe timing", "error", err)
			os.Exit(1)
		}
	}
	executionProbeTimeout := config.GetEnvDuration("STREAM_EXECUTION_PROBE_TIMEOUT", usecase.DefaultExecutionProbeTimeout)
	var liveCreditGate domain.LiveCreditGate
	if config.GetEnvBool("LIVE_CREDIT_GOLIVE_GATE_ENABLED", false) {
		if !config.GetEnvBool("P0_MEDIA_JOIN_ENABLED", false) {
			// the gate sits in the Facebook P0 go-live path; without the media join it would silently do nothing
			logger.Error("LIVE_CREDIT_GOLIVE_GATE_ENABLED needs P0_MEDIA_JOIN_ENABLED=true")
			os.Exit(1)
		}
		creditSecret := strings.TrimSpace(config.GetEnv("LIVE_CREDIT_INTERNAL_SECRET", ""))
		if creditSecret == "" {
			logger.Error("LIVE_CREDIT_GOLIVE_GATE_ENABLED needs LIVE_CREDIT_INTERNAL_SECRET")
			os.Exit(1)
		}
		liveCreditGate = usecase.NewUsageLiveCreditGate(
			config.GetEnv("USAGE_SERVICE_URL", "http://usage-service:8008"), creditSecret,
			config.GetEnvDuration("LIVE_CREDIT_GOLIVE_TIMEOUT", 5*time.Second))
		logger.Info("go-live credit gate is enabled")
	}
	streamUsecase := usecase.NewStreamUsecase(streamRepo, publisher, streamEngine, usecase.Options{
		CreditGate:                 liveCreditGate,
		DefaultMaxDuration:         streamCfg.MaxDuration,
		StartGracePeriod:           streamCfg.StartGracePeriod,
		ExecutionUnreachableGrace:  config.GetEnvDuration("STREAM_EXECUTION_UNREACHABLE_GRACE", 2*time.Minute),
		ExecutionProbeTimeout:      executionProbeTimeout,
		MediaGate:                  mediaGate,
		SupervisorEnabled:          config.GetEnvBool("LIVENTO_FAILURE_SUPERVISOR_ENABLED", false),
		BusinessConvergenceEnabled: config.GetEnvBool("LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED", false),
		ExecutionProber: usecase.NewAIRuntimeProbeClient(
			config.GetEnv("AI_CONNECTOR_INTERNAL_URL", "http://ai-connector-service:8006"),
			resolveAIConnectorInternalSecret(),
			executionProbeTimeout+2*time.Second,
		),
	})
	broadcastDestinationClient := usecase.NewBroadcastDestinationClient(
		config.GetEnv("PLATFORM_CONNECTOR_INTERNAL_URL", "http://platform-connector-service:8005"),
		config.GetEnv("PLATFORM_CONNECTOR_INTERNAL_SECRET", ""),
		config.GetEnvDuration("PLATFORM_CONNECTOR_INTERNAL_TIMEOUT", 5*time.Second),
	)
	aiConnectorInternalSecret := resolveAIConnectorInternalSecret()
	if strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production") &&
		(len(aiConnectorInternalSecret) < 32 || strings.Contains(strings.ToLower(aiConnectorInternalSecret), "change-me")) {
		logger.Error("AI_CONNECTOR_INTERNAL_SECRET must be a strong production secret")
		os.Exit(1)
	}
	aiRuntimeMediaSourceResolver := usecase.NewAIRuntimeMediaSourceClient(
		config.GetEnv("AI_CONNECTOR_INTERNAL_URL", "http://ai-connector-service:8006"),
		aiConnectorInternalSecret,
		config.GetEnvDuration("AI_CONNECTOR_INTERNAL_TIMEOUT", 5*time.Second),
	)
	studioStorage := buildStudioStorage(rootCtx, logger, false)
	layoutStorage := buildStudioStorage(rootCtx, logger, true)
	recordingStorage, err := buildRecordingStorage()
	if err != nil {
		logger.Error("managed LiveKit recording storage is invalid", "error", err)
		os.Exit(1)
	}
	liveKitRuntimeUsecase := usecase.NewLiveKitRuntimeUsecase(streamRepo, lkClient, usecase.LiveKitRuntimeOptions{
		RoomResolver:              aiRuntimeRoomResolver,
		MediaSourceResolver:       aiRuntimeMediaSourceResolver,
		DestinationResolver:       broadcastDestinationClient,
		AllowDirectOutputSecrets:  config.GetEnvBool("LIVEKIT_DIRECT_OUTPUT_SECRETS_ENABLED", !strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production")),
		RecordingStorage:          recordingStorage,
		Assets:                    assetRepo,
		LayoutStorage:             layoutStorage,
		StudioLayoutBaseURL:       config.GetEnv("STUDIO_EGRESS_LAYOUT_URL", ""),
		StudioLayoutSigningSecret: config.GetEnv("STUDIO_LAYOUT_SIGNING_SECRET", ""),
		// Order-code overlay: default OFF. When on, only sessions with "chot qua comment" enabled (and, if the allowlist
		// is set, only those tenants) use the custom layout page.
		StudioOverlayEnabled:         config.GetEnvBool("LIVENTO_STUDIO_OVERLAY_ENABLED", false),
		StudioOverlayTenantAllowlist: strings.Split(config.GetEnv("LIVENTO_STUDIO_OVERLAY_TENANT_ALLOWLIST", ""), ","),
		OverlayResolver: usecase.NewAIRuntimeOverlayClient(
			config.GetEnv("AI_CONNECTOR_INTERNAL_URL", "http://ai-connector-service:8006"),
			aiConnectorInternalSecret,
			config.GetEnvDuration("AI_CONNECTOR_INTERNAL_TIMEOUT", 5*time.Second),
		),
		AvatarChroma: repository.NewPostgresAvatarChromaResolver(dbPool),
		P0Sessions:   mediaRepo,
		MediaBinder:  mediaPlatform,
		P0Profile:    p0EgressProfile(),
	})
	if p0MediaJoin != nil {
		starter, ok := liveKitRuntimeUsecase.(usecase.MediaEgressStarter)
		if !ok {
			logger.Error("LiveKit runtime usecase cannot start media egress")
			os.Exit(1)
		}
		p0MediaJoin.SetEgressStarter(starter)
		p0MediaJoin.SetReadyTrigger(streamUsecase)
	}
	timelineManager := playback.NewTimelineManager(assetRepo, publisher)
	assetUsecase := usecase.NewSessionAssetUsecase(streamRepo, assetRepo, publisher, timelineManager, nil)
	studioMediaUsecase := usecase.NewStudioMediaUsecase(assetRepo, studioStorage, nil)
	streamHandler := httpdelivery.NewStreamHandler(streamUsecase, jwtCfg)
	streamHandler.WithHistory(repository.NewPostgresHistoryRepository(dbPool))
	assetHandler := httpdelivery.NewSessionAssetHandler(assetUsecase, jwtCfg)
	studioMediaHandler := httpdelivery.NewStudioMediaHandler(studioMediaUsecase, jwtCfg)
	liveKitRuntimeHandler := httpdelivery.NewLiveKitRuntimeHandler(liveKitRuntimeUsecase, jwtCfg)
	timelineHandler := httpdelivery.NewTimelineHandler(timelineManager, logger)

	sseBroker := httpdelivery.NewSSEBroker(logger)
	chatPublisher := httpdelivery.NewSSEChatEventPublisher(sseBroker)
	chatSimulatorUsecase := usecase.NewChatSimulatorUsecase(streamRepo, chatRepo, chatPublisher, logger, usecase.ChatSimulatorOptions{
		Enabled:      streamCfg.ChatSimulatorEnabled,
		MaxBatchSize: streamCfg.ChatSimulatorMaxBatchSize,
	})
	chatSimulatorHandler := httpdelivery.NewChatSimulatorHandler(chatSimulatorUsecase, jwtCfg, logger)
	sseHandler := httpdelivery.NewSSEHandler(sseBroker, jwtCfg, logger)
	aiWebhookHandler := httpdelivery.NewInternalAIWebhookHandler(assetUsecase, config.GetEnv("STREAM_AI_WEBHOOK_SECRET", ""), logger)
	runtimeWebhookSecret := strings.TrimSpace(os.Getenv("STREAM_SERVICE_WEBHOOK_SECRET"))
	if runtimeWebhookSecret == "" {
		runtimeWebhookSecret = config.GetEnv("STREAM_AI_WEBHOOK_SECRET", "")
	}
	aiRuntimeHandler := httpdelivery.NewInternalAIRuntimeHandler(streamUsecase, runtimeWebhookSecret, logger)
	if p0MediaJoin != nil && config.GetEnvBool("LIVENTO_FAILURE_SUPERVISOR_ENABLED", false) {
		// P0-FB-020: the failure supervisor reads media health here (read-only, same internal secret).
		aiRuntimeHandler.SetMediaHealth(p0MediaJoin)
	}

	r := chi.NewRouter()
	r.Use(middleware.CurrentWorkspaceMembership(dbPool))
	r.Use(middleware.RequestID)
	r.Use(middleware.TrustedRealIP(strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production")))
	r.Use(middleware.Logger(logger))
	r.Use(middleware.Recovery(logger))
	r.Use(httpserver.BodyLimit(1 << 20))

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})

	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := dbPool.Ping(ctx); err != nil {
			http.Error(w, "database not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("READY"))
	})
	registerSupplementalRoutes := func(r chi.Router) {
		r.Route("/workspaces/{tenantID}/streams/{sessionID}/live-events", func(r chi.Router) {
			sseHandler.RegisterRoutes(r)
		})
		r.Group(func(r chi.Router) {
			r.Use(middleware.Auth(jwtCfg))
			r.Use(middleware.WorkspaceContext)
			r.Get("/workspaces/{tenantID}/streams/{sessionID}/timeline", timelineHandler.GetTimeline)
			r.Get("/workspaces/{tenantID}/streams/{sessionID}/timeline/snapshot", timelineHandler.GetTimelineSnapshot)
		})
	}

	streamHandler.RegisterRoutes(r)
	assetHandler.RegisterRoutes(r)
	studioMediaHandler.RegisterRoutes(r)
	liveKitRuntimeHandler.RegisterRoutes(r)
	chatSimulatorHandler.RegisterRoutes(r)
	registerSupplementalRoutes(r)

	r.Route("/api/v1", func(r chi.Router) {
		liveKitRuntimeHandler.RegisterPublicRoutes(r)
		streamHandler.RegisterRoutes(r)
		assetHandler.RegisterRoutes(r)
		studioMediaHandler.RegisterRoutes(r)
		liveKitRuntimeHandler.RegisterRoutes(r)
		chatSimulatorHandler.RegisterRoutes(r)
		registerSupplementalRoutes(r)
	})

	// Internal Webhook routes (called by ai-connector-service)
	r.Route("/internal/ai", func(r chi.Router) {
		aiWebhookHandler.RegisterRoutes(r)
		aiRuntimeHandler.RegisterRoutes(r)
		httpdelivery.NewInternalAdminSessionsHandler(streamUsecase, httpdelivery.NewPoolSessionLister(dbPool), runtimeWebhookSecret, logger).RegisterRoutes(r)
	})

	schedulerRunner := scheduler.NewRunner(streamUsecase, streamCfg, logger)
	go schedulerRunner.Run(rootCtx)
	if p0MediaJoin != nil {
		go p0MediaJoin.Run(rootCtx)
	}
	recordingReconcileInterval := config.GetEnvDuration("RECORDING_RECONCILE_INTERVAL", 30*time.Second)
	if recordingReconcileInterval < 5*time.Second {
		recordingReconcileInterval = 5 * time.Second
	}
	go func() {
		reconcile := func() {
			if err := liveKitRuntimeUsecase.ReconcilePendingRecordings(rootCtx, 100); err != nil && rootCtx.Err() == nil {
				logger.Warn("recording artifact reconciliation failed", "error", err)
			}
		}
		reconcile()
		ticker := time.NewTicker(recordingReconcileInterval)
		defer ticker.Stop()
		for {
			select {
			case <-rootCtx.Done():
				return
			case <-ticker.C:
				reconcile()
			}
		}
	}()

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%s", port),
		Handler:           httpserver.InstrumentHandler(r),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("stream-service listening", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-rootCtx.Done():
		logger.Info("stream-service shutting down")
	case err := <-errCh:
		if err != nil {
			logger.Error("stream-service failed", "error", err)
			os.Exit(1)
		}
	}

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("server forced to shutdown", "error", err)
		os.Exit(1)
	}

	logger.Info("stream-service stopped")
}

func buildStudioStorage(ctx context.Context, logger *slog.Logger, internalPresign bool) storagepkg.Client {
	endpoint := strings.TrimSpace(firstNonEmptyEnv("S3_ENDPOINT", "MINIO_ENDPOINT"))
	if endpoint != "" && !strings.Contains(endpoint, "://") {
		endpoint = "http://" + endpoint
	}
	publicEndpoint := normalizedEndpoint(firstNonEmptyEnv("S3_PUBLIC_ENDPOINT", "MINIO_PUBLIC_ENDPOINT"))
	if internalPresign {
		publicEndpoint = layoutPresignEndpoint(endpoint, publicEndpoint)
	}
	cfg := storagepkg.Config{
		Endpoint:        endpoint,
		PublicEndpoint:  publicEndpoint,
		Region:          firstNonEmptyEnv("S3_REGION", "AWS_REGION"),
		AccessKeyID:     firstNonEmptyEnv("S3_ACCESS_KEY", "MINIO_ROOT_USER"),
		SecretAccessKey: firstNonEmptyEnv("S3_SECRET_KEY", "MINIO_ROOT_PASSWORD"),
		Bucket:          firstNonEmptyEnv("S3_BUCKET", "MINIO_BUCKET"),
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Bucket == "" {
		logger.Warn("studio object storage disabled; bucket is not configured")
		return nil
	}
	if (cfg.AccessKeyID == "") != (cfg.SecretAccessKey == "") {
		logger.Warn("studio object storage disabled; access key and secret key must be configured together")
		return nil
	}
	client, err := storagepkg.NewS3Client(ctx, cfg)
	if err != nil {
		logger.Warn("studio object storage disabled; client failed", "error", err)
		return nil
	}
	logger.Info("studio object storage initialized", "bucket", cfg.Bucket, "internal_presign", internalPresign)
	return client
}

// layoutPresignEndpoint picks the host baked into the signed URLs the egress renderer fetches. A renderer inside the
// compose network can use the internal endpoint; a hosted one (LiveKit Cloud) cannot reach http://minio:9000, so a
// public endpoint it can reach wins. Loopback addresses are the local-development default and stay internal.
func layoutPresignEndpoint(internal, public string) string {
	parsed, err := url.Parse(public)
	if err != nil || parsed.Host == "" {
		return internal
	}
	switch strings.ToLower(parsed.Hostname()) {
	case "localhost", "127.0.0.1", "::1", "0.0.0.0":
		return internal
	}
	return public
}

func normalizedEndpoint(value string) string {
	value = strings.TrimSpace(value)
	if value != "" && !strings.Contains(value, "://") {
		return "http://" + value
	}
	return value
}

func buildRecordingStorage() (*domain.LiveKitStorageOptions, error) {
	bucket := strings.TrimSpace(firstNonEmptyEnv("S3_BUCKET", "MINIO_BUCKET"))
	accessKey := strings.TrimSpace(firstNonEmptyEnv("S3_ACCESS_KEY", "MINIO_ROOT_USER"))
	secret := strings.TrimSpace(firstNonEmptyEnv("S3_SECRET_KEY", "MINIO_ROOT_PASSWORD"))
	assumeRoleARN := strings.TrimSpace(os.Getenv("LIVEKIT_RECORDING_ASSUME_ROLE_ARN"))
	assumeRoleExternalID := strings.TrimSpace(os.Getenv("LIVEKIT_RECORDING_ASSUME_ROLE_EXTERNAL_ID"))
	required := config.GetEnvBool("LIVEKIT_RECORDING_REQUIRED", false)
	endpoint := strings.TrimSpace(firstNonEmptyEnv("S3_ENDPOINT", "MINIO_ENDPOINT"))
	if endpoint != "" && !strings.Contains(endpoint, "://") {
		endpoint = "http://" + endpoint
	}
	region := strings.TrimSpace(firstNonEmptyEnv("S3_REGION", "AWS_REGION"))

	staticConfigured := accessKey != "" || secret != ""
	roleConfigured := assumeRoleARN != "" || assumeRoleExternalID != ""
	if staticConfigured && roleConfigured {
		return nil, fmt.Errorf("static S3 credentials and recording AssumeRole cannot be configured together")
	}
	if staticConfigured && (accessKey == "" || secret == "") {
		return nil, fmt.Errorf("S3 access key and secret key must be configured together")
	}
	if roleConfigured && (assumeRoleARN == "" || assumeRoleExternalID == "") {
		return nil, fmt.Errorf("recording AssumeRole ARN and external ID must be configured together")
	}
	if roleConfigured && endpoint != "" {
		return nil, fmt.Errorf("recording AssumeRole is supported only with the regional AWS S3 endpoint")
	}
	if bucket == "" {
		if staticConfigured || roleConfigured || required {
			return nil, fmt.Errorf("recording S3 bucket is required")
		}
		return nil, nil
	}
	if region == "" && endpoint == "" {
		return nil, fmt.Errorf("recording S3 region is required when no custom endpoint is configured")
	}
	if !staticConfigured && !roleConfigured {
		if required {
			return nil, fmt.Errorf("managed recording requires either local static credentials or a LiveKit AssumeRole configuration")
		}
		return nil, nil
	}

	return &domain.LiveKitStorageOptions{S3: &domain.LiveKitS3Upload{
		AccessKey:            accessKey,
		Secret:               secret,
		AssumeRoleArn:        assumeRoleARN,
		AssumeRoleExternalID: assumeRoleExternalID,
		Region:               region,
		Endpoint:             endpoint,
		Bucket:               bucket,
		ForcePathStyle:       endpoint != "",
	}}, nil
}

func firstNonEmptyEnv(keys ...string) string {
	for _, key := range keys {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return ""
}

func resolveAIConnectorInternalSecret() string {
	internalSecret := strings.TrimSpace(os.Getenv("AI_CONNECTOR_INTERNAL_SECRET"))
	if internalSecret != "" || strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production") {
		return internalSecret
	}
	return strings.TrimSpace(os.Getenv("AI_RUNTIME_MEDIA_SECRET"))
}

func buildSessionEventPublisher(logger *slog.Logger) (domain.EventPublisher, func()) {
	if !getEnvBool("STREAM_EVENT_PUBLISHING_ENABLED", true) {
		return usecase.NewLoggingPublisher(logger), func() {}
	}
	producer := eventbus.NewProducer(config.LoadKafkaConfig(), logger)
	return usecase.NewKafkaSessionEventPublisher(producer, logger), func() {
		if err := producer.Close(); err != nil {
			logger.Warn("failed to close stream event publisher", "error", err)
		}
	}
}

func getEnvBool(key string, fallback bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback
	}
	return value
}
