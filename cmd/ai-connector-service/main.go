package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	aiconsumer "github.com/livento/livento/cmd/ai-connector-service/internal/delivery/consumer"
	aihttp "github.com/livento/livento/cmd/ai-connector-service/internal/delivery/http"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/repository"
	"github.com/livento/livento/cmd/ai-connector-service/internal/runtimeops"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/httpserver"
	liventomw "github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	logger.Info("Starting ai-connector-service", "version", version)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := observability.BootstrapTracing(ctx, "ai-connector-service", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	// 1. Connect to Database
	dbCfg := config.LoadDatabaseConfig()
	if strings.TrimSpace(dbCfg.URL) == "" && !strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production") {
		// Default local DB for development
		dbCfg.URL = "postgres://postgres:postgres@localhost:5432/livento?sslmode=disable"
	}
	dbPool, err := database.NewPostgresPool(ctx, dbCfg)
	if err != nil {
		logger.Error("Failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer database.Close(dbPool)

	// 2. Initialize Repositories
	jobRepo := repository.NewPostgresJobRepository(dbPool)
	aiRequestRepo := repository.NewPostgresAIRequestRepository(dbPool)
	aiWebhookRepo := repository.NewPostgresAIWebhookRepository(dbPool)
	aiContextRepo := repository.NewPostgresAIContextRepository(dbPool)
	aiRuntimeRepo := repository.NewPostgresAIRuntimeControlRepository(dbPool)

	// 3. Initialize External Clients & Notifiers
	var streamNotifier usecase.StreamServiceNotifier
	streamServiceURL := os.Getenv("STREAM_SERVICE_URL")
	if streamServiceURL != "" {
		streamNotifier = usecase.NewHTTPStreamNotifierWithSecret(streamServiceURL, os.Getenv("STREAM_SERVICE_WEBHOOK_SECRET"), logger)
	} else {
		streamNotifier = usecase.NewNoopStreamNotifier(logger)
	}

	aiRuntime := buildAIRuntime(logger)
	aiContextBuilder := buildAIContextBuilder(aiContextRepo, logger)
	budgetGuard := buildBudgetGuard(logger)

	// 4. Initialize Usecases
	jobUsecase := usecase.NewGenerationJobUsecaseWithOptions(jobRepo, aiRuntime, streamNotifier, logger, usecase.GenerationJobOptions{
		BudgetGuard:        budgetGuard,
		SubmissionDisabled: !getEnvBool("AI_RUNTIME_GENERATION_ENABLED", false),
	})
	aiWebhookPublisher, closeAIWebhookPublisher := buildAIWebhookPublisher(logger)
	defer closeAIWebhookPublisher()
	webhookSecret := firstNonEmptyString(os.Getenv("AI_WEBHOOK_SECRET"), os.Getenv("AI_SIGNATURE_SECRET"))
	webhookRequireSignature := getEnvBool("AI_WEBHOOK_SIGNATURE_REQUIRED", strings.EqualFold(os.Getenv("APP_ENV"), "production"))
	webhookTimestampTolerance := config.GetEnvDuration("AI_WEBHOOK_TIMESTAMP_TOLERANCE", 5*time.Minute)
	// Cost evidence ingest is off by default: when off, ai.cost.reported is recorded like any unknown event and nothing else.
	var sessionCosts domain.SessionCostStore
	if getEnvBool("LIVENTO_COST_EVENTS_ENABLED", false) {
		sessionCosts = repository.NewPostgresSessionCostRepository(dbPool)
	}
	webhookReceiver := usecase.NewAIWebhookReceiver(jobUsecase, aiWebhookRepo, aiWebhookPublisher, logger, usecase.AIWebhookReceiverOptions{
		Secret:             webhookSecret,
		RequireSignature:   webhookRequireSignature,
		TimestampTolerance: webhookTimestampTolerance,
		LockTTL:            config.GetEnvDuration("AI_WEBHOOK_LOCK_TTL", 2*time.Minute),
		ProcessingTimeout:  config.GetEnvDuration("AI_WEBHOOK_PROCESSING_TIMEOUT", 30*time.Second),
		Costs:              sessionCosts,
	})
	webhookSignatureMiddleware := liventomw.AIHMACSignature(liventomw.AIHMACSignatureOptions{
		Secret:             webhookSecret,
		RequireSignature:   webhookRequireSignature,
		TimestampTolerance: webhookTimestampTolerance,
		MaxBodyBytes:       int64(config.GetEnvInt("AI_WEBHOOK_MAX_BODY_BYTES", 1<<20)),
	})
	// "Chốt qua comment" order tracking: DEFAULT OFF (LIVENTO_ORDER_TRACKING_ENABLED). Unset, no comment is parsed,
	// nothing is written and the order-tracking routes answer 404 ORDER_TRACKING_DISABLED.
	var orderRepo domain.OrderTrackingRepository
	var orderTracking *usecase.OrderTrackingService
	if getEnvBool("LIVENTO_ORDER_TRACKING_ENABLED", false) {
		orderRepo = repository.NewPostgresOrderTrackingRepository(dbPool)
		orderTracking = usecase.NewOrderTrackingService(orderRepo, logger)
	}
	liveChatUsecase := usecase.NewLiveChatInputUsecase(aiRuntime, logger, usecase.LiveChatInputOptions{
		CallbackURL:        resolveAIRuntimeCallbackURL(),
		DefaultAISessionID: strings.TrimSpace(os.Getenv("AI_RUNTIME_DEFAULT_SESSION_ID")),
		OutputRequested: domain.LiveChatOutputRequested{
			Text:  getEnvBool("AI_RUNTIME_CHAT_OUTPUT_TEXT", true),
			Audio: getEnvBool("AI_RUNTIME_CHAT_OUTPUT_AUDIO", false),
			Video: getEnvBool("AI_RUNTIME_CHAT_OUTPUT_VIDEO", false),
		},
		IdempotencyStore:      aiRequestRepo,
		AIContextBuilder:      aiContextBuilder,
		AllowAIWithoutContext: getEnvBool("AI_CONTEXT_ALLOW_AI_WITHOUT_CONTEXT", false),
		IdempotencyLockTTL:    config.GetEnvDuration("AI_REQUEST_IDEMPOTENCY_LOCK_TTL", 2*time.Minute),
		RequestTimeout:        config.GetEnvDuration("AI_RUNTIME_CHAT_TIMEOUT", 10*time.Second),
		BudgetGuard:           budgetGuard,
		AISessionResolver:     aiRuntimeRepo,
		StreamBindingResolver: aiRuntimeRepo,
		OrderTracking:         orderTracking,
	})
	runtimeObserver, resumeRuntimeObserver, closeRuntimeObserver := buildAIRuntimeEventBridge(ctx, aiRuntimeRepo, logger)
	scriptEndBridge, _ := runtimeObserver.(*usecase.RuntimeControlEventBridge)
	defer closeRuntimeObserver()
	// P0-FB-018 S5: Live Credit lease loop. DEFAULT OFF (LIVE_CREDIT_ENFORCEMENT): when off
	// nothing is built and no network call is made.
	leaseLoop := buildLiveCreditLeaseLoop(ctx, aiRuntime, logger)
	if leaseLoop != nil {
		leaseLoop.SetSupervisorAware(getEnvBool("LIVENTO_FAILURE_SUPERVISOR_ENABLED", false))
		defer leaseLoop.Close()
		runtimeObserver = usecase.MultiObserver{runtimeObserver, leaseLoop}
	}
	if executioncontract.RescueCommandsEnabled() {
		if err := executioncontract.ValidateProbeTiming(executioncontract.ProbeTimingFromEnv()); err != nil {
			logger.Error("invalid rescue probe timing", "error", err)
			os.Exit(1)
		}
	}
	// BYOK avatar (a workspace's own avatar-provider account): DEFAULT OFF (LIVENTO_BYOK_AVATAR_ENABLED). Off, no key is read,
	// nothing is built and the routes answer 404 BYOK_AVATAR_DISABLED. On without keys the service refuses to start.
	var byokAvatars *usecase.AvatarConnectionService
	if getEnvBool("LIVENTO_BYOK_AVATAR_ENABLED", false) {
		svc, err := buildBYOKAvatar(repository.NewPostgresAvatarConnectionRepository(dbPool), aiRuntime, os.Getenv)
		if err != nil {
			logger.Error("LIVENTO_BYOK_AVATAR_ENABLED is on but the service cannot start", "reason", err.Error())
			os.Exit(1)
		}
		byokAvatars = svc
	}
	// Product intake (free text -> facts the merchant ticks): DEFAULT OFF (LIVENTO_PRODUCT_INTAKE_ENABLED). Off, nothing is built
	// and the routes answer 404. On without the Runtime internal token the service refuses to start.
	var productIntake *usecase.ProductIntakeService
	if getEnvBool("LIVENTO_PRODUCT_INTAKE_ENABLED", false) {
		svc, err := buildProductIntake(repository.NewPostgresProductIntakeRepository(dbPool), aiRuntime, os.Getenv, logger)
		if err != nil {
			logger.Error("LIVENTO_PRODUCT_INTAKE_ENABLED is on but the service cannot start", "reason", err.Error())
			os.Exit(1)
		}
		productIntake = svc
	}
	runtimeControlOptions := usecase.AIRuntimeControlOptions{
		Logger:                   logger,
		Observer:                 runtimeObserver,
		BudgetGuard:              budgetGuard,
		RequireLiveForFacebookP0: getEnvBool("P0_MEDIA_JOIN_ENABLED", false),
		// Must stay below stream-service STREAM_EXECUTION_PROBE_TIMEOUT.
		ExecutionProbeTimeout: config.GetEnvDuration("AI_RUNTIME_PROBE_TIMEOUT", usecase.DefaultExecutionProbeTimeout),
	}
	// 0 disables the daily cap of prepares that never went live (decided: 3 per workspace per Vietnam day).
	runtimeControlOptions.MaxUnbroadcastPrepares = config.GetEnvInt("AI_PREPARE_MAX_UNBROADCAST_PER_DAY", 3)
	if leaseLoop != nil {
		runtimeControlOptions.LeaseGate = leaseLoop
		runtimeControlOptions.PrepareGate = leaseLoop
	}
	if byokAvatars != nil {
		runtimeControlOptions.AvatarCredentials = byokAvatars
	}
	if ending := newStreamRuntimeNotifier(streamServiceURL); ending != nil {
		runtimeControlOptions.ExecutionEnding = ending
		runtimeControlOptions.ExecutionFailed = ending
	}
	runtimeControlUsecase := usecase.NewAIRuntimeControlUsecase(aiRuntimeRepo, aiRuntimeRepo, aiRuntime, runtimeControlOptions)
	// DEFAULT OFF (AI_AUTO_END_ON_SCRIPT_COMPLETE): the live ends by itself after the AI host spoke
	// the closing unit of the approved script.
	if scriptEndBridge != nil && getEnvBool("AI_AUTO_END_ON_SCRIPT_COMPLETE", false) {
		if commander, ok := runtimeControlUsecase.(usecase.ScriptCompleteCommander); ok {
			scriptEndBridge.EndOnScriptComplete(commander)
			logger.Info("the live ends automatically after the closing unit")
		} else {
			logger.Warn("AI_AUTO_END_ON_SCRIPT_COMPLETE ignored: the runtime control usecase cannot send it")
		}
	}
	resumeRuntimeObserver()
	if leaseLoop != nil {
		commander, ok := runtimeControlUsecase.(usecase.SystemEndCommander)
		if !ok {
			logger.Error("LIVE_CREDIT_ENFORCEMENT requires the runtime control usecase to send system commands")
			os.Exit(1)
		}
		leaseLoop.SetCommander(commander)
		// Retrying, paginated and periodic: a failed scan or a session claimed later is picked up.
		leaseLoop.RunRecovery(aiRuntimeRepo)
	}
	runtimeAvatarUsecase := usecase.NewAIRuntimeAvatarUsecase(aiRuntimeRepo, aiRuntime, usecase.AIRuntimeControlOptions{
		Logger: logger,
	})
	liveAvatarUsecase, ttsVoiceProfileUsecase, ttsVoiceReconciler, closeLiveAvatar := buildLiveAvatar(aiRuntimeRepo, aiRuntimeRepo, aiRuntimeRepo, logger)
	defer closeLiveAvatar()
	if ttsVoiceReconciler != nil {
		go ttsVoiceReconciler.Run(ctx)
	}
	runtimeCatalogPreparer := usecase.NewDefaultRuntimeCatalogPreparer(aiContextRepo, runtimeControlUsecase, usecase.RuntimeCatalogPreparerOptions{
		MaxProducts:        getEnvInt("AI_RUNTIME_CATALOG_MAX_PRODUCTS", 20),
		ClaimsPerProduct:   getEnvInt("AI_RUNTIME_CATALOG_CLAIMS_PER_PRODUCT", 8),
		VariantsPerProduct: getEnvInt("AI_RUNTIME_CATALOG_VARIANTS_PER_PRODUCT", 20),
		CreateRunPlan:      getEnvBool("AI_RUNTIME_AUTO_CREATE_PLAN", true),
		SessionRepo:        aiRuntimeRepo,
	})
	merchantPreparationOptions := usecase.MerchantPreparationOptions{
		Policy:             aiRuntimeRepo,
		MaxProducts:        getEnvInt("AI_RUNTIME_CATALOG_MAX_PRODUCTS", 20),
		ClaimsPerProduct:   getEnvInt("AI_MERCHANT_PREPARATION_CLAIMS_PER_PRODUCT", 40),
		VariantsPerProduct: getEnvInt("AI_RUNTIME_CATALOG_VARIANTS_PER_PRODUCT", 20),
	}
	if readiness := newStreamRuntimeNotifier(streamServiceURL); readiness != nil {
		merchantPreparationOptions.Readiness = readiness
	}
	if orderRepo != nil {
		merchantPreparationOptions.OrderCodes = orderRepo
	}
	merchantPreparation := usecase.NewMerchantPreparationManager(
		aiContextRepo, runtimeControlUsecase, aiRuntimeRepo, aiRuntime, merchantPreparationOptions,
	)

	// 5. Initialize Delivery (HTTP)
	jobHandler := aihttp.NewJobHandler(jobUsecase)

	webhookHandler := aihttp.NewAIWebhookHandler(webhookReceiver, logger)
	runtimeHandler := aihttp.NewAIRuntimeHandler(runtimeControlUsecase, runtimeAvatarUsecase, runtimeCatalogPreparer)
	runtimeHandler.SetAvatarCatalog(usecase.NewAvatarCatalogUsecaseWithCustom(aiRuntimeRepo, byokAvatars != nil))
	if byokAvatars != nil {
		runtimeHandler.SetAvatarConnections(byokAvatars)
	}
	runtimeHandler.SetMerchantPreparation(merchantPreparation)
	if productIntake != nil {
		runtimeHandler.SetProductIntake(productIntake)
	}
	if voiceSource, ok := aiRuntime.(domain.TTSVoiceSource); ok {
		runtimeHandler.SetTTSVoices(usecase.NewTTSVoiceUsecase(voiceSource))
	}
	if previewSource, ok := aiRuntime.(domain.TTSVoicePreviewSource); ok {
		runtimeHandler.SetTTSPreview(usecase.NewTTSVoicePreviewUsecase(previewSource))
	}
	liveAvatarHandler := aihttp.NewLiveAvatarHandler(liveAvatarUsecase)
	ttsVoiceProfileHandler := aihttp.NewTTSVoiceProfileHandler(
		ttsVoiceProfileUsecase,
		int64(config.GetEnvInt("LIVEAVATAR_TTS_MAX_REFERENCE_WAV_BYTES", 1<<20)),
	)
	runtimeOperatorHandler := aihttp.NewAIRuntimeOperatorHandler(
		aiRuntime,
		runtimeControlUsecase,
		os.Getenv("AI_RUNTIME_OPERATOR_SECRET"),
		aiRuntimeMediaSecret(),
	)
	if follow, ok := runtimeControlUsecase.(usecase.OverlayLiveFollow); ok && orderRepo != nil {
		runtimeOperatorHandler.SetOverlay(usecase.NewOverlayService(orderRepo, follow))
	}
	ttsVoiceReconciliationHandler := aihttp.NewTTSVoiceReconciliationHandler(
		ttsVoiceReconciler,
		os.Getenv("AI_RUNTIME_OPERATOR_SECRET"),
	)
	// P0-FB-019 C-TERMINAL-001 receiver: DISABLED unless both the flag and a
	// dedicated secret are set; otherwise every call is rejected 503.
	terminalRepo := repository.NewPostgresTerminalOutcomeRepository(dbPool)
	terminalHandler := aihttp.NewAIRuntimeTerminalHandler(
		terminalRepo,
		getEnvBool("AI_EXECUTION_TERMINAL_ENABLED", false),
		os.Getenv("AI_EXECUTION_TERMINAL_SECRET"),
	)
	// P0-FB-019 step 3 business convergence: DEFAULT OFF (LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED).
	// Its retry scan runs by itself: it needs neither the failure supervisor nor its flag.
	terminalConverger, convergenceScanner := buildTerminalConvergence(terminalRepo, aiRuntimeRepo, streamServiceURL, logger)
	if terminalConverger != nil {
		terminalHandler.SetConverger(terminalConverger)
		go convergenceScanner.Run(ctx)
	}
	// P0-FB-021 merchant outcomes facade: DEFAULT OFF (LIVENTO_MERCHANT_OUTCOMES_ENABLED). Unset, the handler
	// has no reader, answers MERCHANT_OUTCOMES_DISABLED and does no store or Runtime work.
	if getEnvBool("LIVENTO_MERCHANT_OUTCOMES_ENABLED", false) {
		deps := usecase.MerchantOutcomesDeps{Sessions: aiRuntimeRepo, Terminals: terminalRepo, Business: aiRuntimeRepo}
		deps.Commands, _ = any(aiRuntimeRepo).(domain.AIRuntimeExecutionCommandReader)
		deps.Execution, _ = any(aiRuntime).(usecase.RuntimeExecutionClient)
		runtimeHandler.SetMerchantOutcomes(usecase.NewMerchantOutcomesReader(deps))
	}
	if orderTracking != nil {
		runtimeHandler.SetOrderTracking(orderTracking)
		go runOrderTrackingSweep(ctx, orderRepo, logger)
	}
	// P0-FB-020 failure supervisor: DEFAULT OFF (LIVENTO_FAILURE_SUPERVISOR_ENABLED). When off
	// nothing is built, no goroutine runs and the health route answers 503.
	failureSupervisor := buildFailureSupervisor(ctx, aiRuntimeRepo, runtimeControlUsecase, terminalRepo, runtimeObserver, leaseLoop, streamServiceURL, logger)
	failureSupervisorHandler := aihttp.NewFailureSupervisorHandler(nil, "")
	if failureSupervisor != nil {
		failureSupervisorHandler = aihttp.NewFailureSupervisorHandler(failureSupervisor, os.Getenv("FAILURE_SUPERVISOR_SECRET"))
		failureSupervisor.SetConverger(terminalConverger) // nil keeps the 020 behavior
		go failureSupervisor.Run(ctx)
	}
	chatConsumers := startChatConsumers(ctx, liveChatUsecase, logger)
	defer closeChatConsumers(chatConsumers, logger)
	scriptBinder, _ := merchantPreparation.(usecase.MerchantScriptBinder)
	runtimeLifecycleConsumers := startRuntimeLifecycleConsumers(ctx, runtimeControlUsecase, runtimeCatalogPreparer, scriptBinder, aiRuntimeRepo, streamServiceURL, logger)
	defer closeChatConsumers(runtimeLifecycleConsumers, logger)

	// 6. Setup Router
	r := chi.NewRouter()
	r.Use(liventomw.CurrentWorkspaceMembership(dbPool))
	r.Use(middleware.RequestID)
	r.Use(liventomw.TrustedRealIP(strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production")))
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(httpserver.BodyLimit(1 << 20))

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
		if health, err := runtimeControlUsecase.Readiness(ctx); err != nil || !health.OK {
			http.Error(w, "AI runtime not ready", http.StatusServiceUnavailable)
			return
		}
		if err := consumerGroupsReady(chatConsumers, runtimeLifecycleConsumers); err != nil {
			http.Error(w, "event consumers not ready", http.StatusServiceUnavailable)
			return
		}
		if ttsVoiceReconciler != nil && !ttsVoiceReconciler.Ready() {
			http.Error(w, "TTS voice reconciliation not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("READY"))
	})

	// API Routes
	r.Route("/api/v1/workspaces/{tenantID}/generation/jobs", func(r chi.Router) {
		r.Use(liventomw.Auth(config.LoadJWTConfig()))
		r.Use(liventomw.WorkspaceContext)
		jobHandler.RegisterRoutes(r)
	})
	r.Route("/api/v1/workspaces/{tenantID}/ai-runtime", func(r chi.Router) {
		r.Use(liventomw.Auth(config.LoadJWTConfig()))
		r.Use(liventomw.WorkspaceContext)
		runtimeHandler.RegisterRoutes(r)
	})
	r.Route("/api/v1/workspaces/{tenantID}/live-avatar", func(r chi.Router) {
		r.Use(liventomw.Auth(config.LoadJWTConfig()))
		r.Use(liventomw.WorkspaceContext)
		liveAvatarHandler.RegisterRoutes(r)
		ttsVoiceProfileHandler.RegisterRoutes(r)
	})
	r.Route("/internal/v1/ai-runtime", runtimeOperatorHandler.RegisterRoutes)
	r.Route("/api/v1/operations/ai-runtime", func(r chi.Router) {
		r.Use(liventomw.Auth(config.LoadJWTConfig()))
		runtimeops.New(runtimeops.Options{
			Origin:      os.Getenv("AI_RUNTIME_BASE_URL"),
			ViewerToken: aiRuntimeViewerToken(),
			AdminToken:  os.Getenv("AI_RUNTIME_ADMIN_TOKEN"),
			UserIDs:     strings.Split(os.Getenv("AI_RUNTIME_OPERATOR_USER_IDS"), ","),
			Production:  strings.EqualFold(os.Getenv("APP_ENV"), "production"),
			Logger:      logger,
		}).RegisterRoutes(r)
	})
	r.Route("/internal/v1/tts-voice-reconciliation", ttsVoiceReconciliationHandler.RegisterRoutes)
	r.Route("/internal/v1/execution-terminal", terminalHandler.RegisterRoutes)
	r.Route("/internal/v1/failure-supervisor", failureSupervisorHandler.RegisterRoutes)

	// Webhook Routes
	r.Group(func(r chi.Router) {
		r.Use(webhookSignatureMiddleware)
		webhookHandler.RegisterRoutes(r)
	})

	// 7. Start Server
	port := os.Getenv("PORT")
	if port == "" {
		port = "8006"
	}

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%s", port),
		Handler:           httpserver.InstrumentHandler(r),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      config.GetEnvDuration("AI_CONNECTOR_WRITE_TIMEOUT", 60*time.Second),
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		logger.Info("Server listening", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("Server failed", "error", err)
			os.Exit(1)
		}
	}()

	// Graceful shutdown
	<-ctx.Done()

	logger.Info("Shutting down server...")

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("Server forced to shutdown", "error", err)
		os.Exit(1)
	}
}

func buildAIRuntime(logger *slog.Logger) interface {
	usecase.AIRuntimeClient
	usecase.LiveInputRuntimeClient
	usecase.AIRuntimeProviderClient
	usecase.MerchantScriptAuthoringClient
} {
	baseURL := strings.TrimSpace(os.Getenv("AI_RUNTIME_BASE_URL"))
	if baseURL == "" {
		if strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production") {
			logger.Error("AI_RUNTIME_BASE_URL is required in production")
			os.Exit(1)
		}
		logger.Warn("AI_RUNTIME_BASE_URL is not configured; using dummy AI runtime")
		return usecase.NewDummyAIRuntime(logger)
	}
	viewerToken := aiRuntimeViewerToken()
	adminToken := strings.TrimSpace(os.Getenv("AI_RUNTIME_ADMIN_TOKEN"))
	operatorSecret := strings.TrimSpace(os.Getenv("AI_RUNTIME_OPERATOR_SECRET"))
	mediaSecret := aiRuntimeMediaSecret()
	if executioncontract.RescueCommandsEnabled() && adminToken == "" {
		logger.Error("AI_RUNTIME_ADMIN_TOKEN is required when LIVENTO_P0_RESCUE_COMMANDS is on")
		os.Exit(1)
	}
	if strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production") {
		if viewerToken == "" {
			logger.Error("AI_RUNTIME_VIEWER_TOKEN is required in production")
			os.Exit(1)
		}
		if operatorSecret != "" && adminToken == "" {
			logger.Error("AI_RUNTIME_ADMIN_TOKEN is required when the operator API is enabled")
			os.Exit(1)
		}
		if operatorSecret != "" && (len(operatorSecret) < 32 || strings.Contains(strings.ToLower(operatorSecret), "change-me")) {
			logger.Error("AI_RUNTIME_OPERATOR_SECRET must be a strong production secret")
			os.Exit(1)
		}
		if mediaSecret == "" || len(mediaSecret) < 32 || strings.Contains(strings.ToLower(mediaSecret), "change-me") {
			logger.Error("AI_RUNTIME_MEDIA_SECRET must be a strong production secret")
			os.Exit(1)
		}
		if operatorSecret != "" && mediaSecret == operatorSecret {
			logger.Error("AI_RUNTIME_MEDIA_SECRET must be different from AI_RUNTIME_OPERATOR_SECRET")
			os.Exit(1)
		}
	}
	return usecase.NewHTTPAIRuntimeClientWithOptions(usecase.AIRuntimeClientOptions{
		BaseURL:   baseURL,
		ViewerKey: viewerToken,
		AdminKey:  adminToken,
		// Secret shared with the Runtime's AVATAR_INTERNAL_TOKEN; without it catalog avatars cannot start.
		InternalToken: os.Getenv("AI_RUNTIME_INTERNAL_TOKEN"),
		Timeout:       config.GetEnvDuration("AI_RUNTIME_TIMEOUT", 30*time.Second),
		Logger:        logger,
	})
}

func aiRuntimeMediaSecret() string {
	mediaSecret := strings.TrimSpace(os.Getenv("AI_RUNTIME_MEDIA_SECRET"))
	if mediaSecret != "" || strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production") {
		return mediaSecret
	}
	return strings.TrimSpace(os.Getenv("AI_RUNTIME_OPERATOR_SECRET"))
}

func buildAIRuntimeEventBridge(
	ctx context.Context,
	repo domain.AIRuntimeSessionRepository,
	logger *slog.Logger,
) (usecase.RuntimeSessionObserver, func(), func()) {
	if !getEnvBool("AI_RUNTIME_EVENT_BRIDGE_ENABLED", true) {
		logger.Info("AI runtime control event bridge disabled")
		return usecase.NoopRuntimeSessionObserver{}, func() {}, func() {}
	}
	baseURL := strings.TrimSpace(os.Getenv("AI_RUNTIME_BASE_URL"))
	if baseURL == "" {
		logger.Warn("AI runtime control event bridge unavailable without AI_RUNTIME_BASE_URL")
		return usecase.NoopRuntimeSessionObserver{}, func() {}, func() {}
	}
	producer := eventbus.NewProducer(config.LoadKafkaConfig(), logger)
	bridge := usecase.NewRuntimeControlEventBridge(ctx, producer, usecase.RuntimeControlEventBridgeOptions{
		BaseURL:        baseURL,
		ViewerToken:    aiRuntimeViewerToken(),
		RetryMin:       config.GetEnvDuration("AI_RUNTIME_WS_RETRY_MIN", time.Second),
		RetryMax:       config.GetEnvDuration("AI_RUNTIME_WS_RETRY_MAX", 30*time.Second),
		PublishTimeout: config.GetEnvDuration("AI_RUNTIME_EVENT_PUBLISH_TIMEOUT", 5*time.Second),
		Logger:         logger,
	})
	// Resumed by the caller once the commander of the automatic end is installed, so a closing
	// event received right after a restart is not dropped.
	resume := func() {
		active, err := repo.ListActiveRuntimeSessions(ctx, getEnvInt("AI_RUNTIME_WS_RESUME_LIMIT", 500))
		if err != nil {
			logger.Warn("failed to resume active AI runtime control event bridges", "error", err)
			return
		}
		bridge.Resume(active)
	}
	return bridge, resume, func() {
		bridge.Close()
		if err := producer.Close(); err != nil {
			logger.Warn("failed to close AI runtime event publisher", "error", err)
		}
	}
}

// buildLiveCreditLeaseLoop returns nil unless LIVE_CREDIT_ENFORCEMENT is on. On, it fails
// closed at startup: without a real Runtime, an admin token, usage-service and the
// internal secret, no session could be leased and the service refuses to run.
func buildLiveCreditLeaseLoop(ctx context.Context, aiRuntime any, logger *slog.Logger) *usecase.LiveCreditLeaseLoop {
	if !getEnvBool("LIVE_CREDIT_ENFORCEMENT", false) {
		return nil
	}
	runtime, ok := aiRuntime.(usecase.LeaseRuntime)
	secret := strings.TrimSpace(os.Getenv("LIVE_CREDIT_INTERNAL_SECRET"))
	if !ok || secret == "" || strings.TrimSpace(os.Getenv("AI_RUNTIME_ADMIN_TOKEN")) == "" {
		logger.Error("LIVE_CREDIT_ENFORCEMENT requires AI_RUNTIME_BASE_URL, AI_RUNTIME_ADMIN_TOKEN and LIVE_CREDIT_INTERNAL_SECRET")
		os.Exit(1)
	}
	client := usecase.NewHTTPLiveCreditClient(
		config.GetEnv("USAGE_SERVICE_URL", "http://usage-service:8008"), secret,
		config.GetEnvDuration("LIVE_CREDIT_SERVICE_TIMEOUT", 3*time.Second))
	// Closing reserve 120000 ms confirmed by Anh 2026-10-03; it must equal usage-service's. The rest are
	// DR-CONFIG-001 implementation defaults.
	loop := usecase.NewLiveCreditLeaseLoop(ctx, client, runtime, usecase.LiveCreditLeaseConfig{
		ClosingReserveMS: int64(config.GetEnvInt("LIVE_CREDIT_CLOSING_RESERVE_MS", 120000)),
		RenewMargin:      config.GetEnvDuration("LIVE_CREDIT_RENEW_MARGIN", 15*time.Second),
		RetryInterval:    config.GetEnvDuration("LIVE_CREDIT_RETRY_INTERVAL", 5*time.Second),
		PollInterval:     config.GetEnvDuration("LIVE_CREDIT_CLOSING_POLL_INTERVAL", 2*time.Second),
		RecoverInterval:  config.GetEnvDuration("LIVE_CREDIT_RECOVER_INTERVAL", 30*time.Second),
		RecoverPageSize:  config.GetEnvInt("LIVE_CREDIT_RECOVER_PAGE_SIZE", 200),
		PreLiveGrace:     config.GetEnvDuration("LIVE_CREDIT_PRELIVE_GRACE", 60*time.Second),
		PreLiveMax:       config.GetEnvDuration("LIVE_CREDIT_PRELIVE_MAX", 10*time.Minute),
	}, logger)
	logger.Info("Live Credit enforcement enabled (start fails closed if usage-service is unreachable)")
	return loop
}

// buildFailureSupervisor returns nil unless LIVENTO_FAILURE_SUPERVISOR_ENABLED is on. On, it fails
// closed at startup: without the runtime-session store, the control usecase, the terminal store, the
// stream-service callback and the health secret, no failure could be driven to a safe terminal.
func buildFailureSupervisor(ctx context.Context, sessions any, control any, terminals any, observer usecase.RuntimeSessionObserver, lease *usecase.LiveCreditLeaseLoop, streamServiceURL string, logger *slog.Logger) *usecase.FailureSupervisor {
	if !getEnvBool("LIVENTO_FAILURE_SUPERVISOR_ENABLED", false) {
		return nil
	}
	// A partitioned Runtime can only be fenced after Stop is abandoned by its
	// own 018 lease expiry. Never start the supervisor without that backstop
	// and the enabled 019 terminal receiver.
	if lease == nil || !getEnvBool("AI_EXECUTION_TERMINAL_ENABLED", false) || strings.TrimSpace(os.Getenv("AI_EXECUTION_TERMINAL_SECRET")) == "" {
		logger.Error("LIVENTO_FAILURE_SUPERVISOR_ENABLED requires LIVE_CREDIT_ENFORCEMENT, AI_EXECUTION_TERMINAL_ENABLED and AI_EXECUTION_TERMINAL_SECRET")
		os.Exit(1)
	}
	repo, repoOK := sessions.(usecase.SupervisorSessions)
	execution, execOK := control.(usecase.SupervisorExecution)
	fence, fenceOK := control.(usecase.SupervisorFence)
	store, storeOK := terminals.(usecase.SupervisorTerminals)
	cleanupSessions, cleanupSessionsOK := sessions.(usecase.SupervisorCleanupSessions)
	cleanupTerminals, cleanupTerminalsOK := terminals.(usecase.SupervisorCleanupTerminals)
	notifier := newStreamRuntimeNotifier(streamServiceURL)
	if !repoOK || !execOK || !fenceOK || !storeOK || !cleanupSessionsOK || !cleanupTerminalsOK || notifier == nil || strings.TrimSpace(os.Getenv("FAILURE_SUPERVISOR_SECRET")) == "" ||
		strings.TrimSpace(os.Getenv("AI_RUNTIME_BASE_URL")) == "" || strings.TrimSpace(os.Getenv("AI_RUNTIME_ADMIN_TOKEN")) == "" {
		logger.Error("LIVENTO_FAILURE_SUPERVISOR_ENABLED requires AI_RUNTIME_BASE_URL, AI_RUNTIME_ADMIN_TOKEN, STREAM_SERVICE_URL, STREAM_SERVICE_WEBHOOK_SECRET and FAILURE_SUPERVISOR_SECRET")
		os.Exit(1)
	}
	deps := usecase.FailureSupervisorDeps{
		Sessions: repo, Execution: execution, Fence: fence, Terminals: store, Notifier: notifier, Observer: observer, Logger: logger,
		CleanupSessions: cleanupSessions, CleanupTerminals: cleanupTerminals,
	}
	if lease != nil {
		deps.Lease = lease
	}
	deps.Media = usecase.NewHTTPStreamMediaHealthClient(streamServiceURL, os.Getenv("STREAM_SERVICE_WEBHOOK_SECRET"), config.GetEnvDuration("STREAM_SERVICE_RUNTIME_TIMEOUT", 5*time.Second))
	if secret := strings.TrimSpace(os.Getenv("LIVE_CREDIT_INTERNAL_SECRET")); secret != "" {
		deps.Liveness = usecase.NewHTTPLiveCreditLivenessClient(
			config.GetEnv("USAGE_SERVICE_URL", "http://usage-service:8008"), secret,
			config.GetEnvDuration("LIVE_CREDIT_SERVICE_TIMEOUT", 3*time.Second))
	}
	supervisor, err := usecase.NewFailureSupervisor(usecase.FailureSupervisorConfig{
		Interval:              config.GetEnvDuration("FAILURE_SUPERVISOR_INTERVAL", 10*time.Second),
		PageSize:              config.GetEnvInt("FAILURE_SUPERVISOR_PAGE_SIZE", 200),
		Concurrency:           config.GetEnvInt("FAILURE_SUPERVISOR_CONCURRENCY", 8),
		ReadTimeout:           config.GetEnvDuration("FAILURE_SUPERVISOR_READ_TIMEOUT", usecase.DefaultExecutionProbeTimeout),
		RuntimeLostGrace:      config.GetEnvDuration("FAILURE_SUPERVISOR_RUNTIME_LOST_GRACE", 90*time.Second),
		RuntimeTerminalGrace:  config.GetEnvDuration("FAILURE_SUPERVISOR_RUNTIME_TERMINAL_GRACE", 120*time.Second),
		UnhealthyGrace:        config.GetEnvDuration("FAILURE_SUPERVISOR_UNHEALTHY_GRACE", 120*time.Second),
		LeaseBackstopGrace:    config.GetEnvDuration("FAILURE_SUPERVISOR_LEASE_BACKSTOP_GRACE", 60*time.Second),
		MediaFaultGrace:       config.GetEnvDuration("FAILURE_SUPERVISOR_MEDIA_FAULT_GRACE", 120*time.Second),
		PlatformFaultGrace:    config.GetEnvDuration("FAILURE_SUPERVISOR_PLATFORM_FAULT_GRACE", 180*time.Second),
		LiveGoneGrace:         config.GetEnvDuration("FAILURE_SUPERVISOR_LIVE_GONE_GRACE", 30*time.Second),
		LiveGoneRecheckGap:    config.GetEnvDuration("FAILURE_SUPERVISOR_LIVE_GONE_RECHECK_GAP", 15*time.Second),
		StartingMax:           config.GetEnvDuration("FAILURE_SUPERVISOR_STARTING_MAX", 15*time.Minute),
		StoppingStaleAfter:    config.GetEnvDuration("FAILURE_SUPERVISOR_STOPPING_STALE_AFTER", 5*time.Minute),
		OrphanGrace:           config.GetEnvDuration("FAILURE_SUPERVISOR_ORPHAN_GRACE", 120*time.Second),
		LivenessWriteInterval: config.GetEnvDuration("FAILURE_SUPERVISOR_LIVENESS_INTERVAL", 30*time.Second),
		FenceMaxAttempts:      config.GetEnvInt("FAILURE_SUPERVISOR_FENCE_MAX_ATTEMPTS", 12),
		NotifyMaxAttempts:     config.GetEnvInt("FAILURE_SUPERVISOR_NOTIFY_MAX_ATTEMPTS", 12),
	}, deps)
	if err != nil {
		logger.Error("failure supervisor could not be built", "error", err)
		os.Exit(1)
	}
	logger.Info("failure supervisor enabled")
	return supervisor
}

// buildTerminalConverger returns nil unless LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED is on. On, it fails
// closed at startup: convergence reads the terminal store and the business status and calls
// stream-service, so it needs the enabled terminal receiver, the stream-service URL and its secret.
func buildTerminalConvergence(terminals any, sessions any, streamServiceURL string, logger *slog.Logger) (*usecase.TerminalConverger, *usecase.ConvergenceScanner) {
	if !getEnvBool("LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED", false) {
		return nil, nil
	}
	reconciler, reconcilerOK := terminals.(domain.TerminalReconciler)
	business, businessOK := sessions.(domain.StreamStatusReader)
	mappings, mappingsOK := sessions.(usecase.ConvergenceMappings)
	pager, pagerOK := sessions.(usecase.SupervisorCleanupSessions)
	reader, readerOK := terminals.(usecase.TerminalConvergenceReader)
	notifier := newStreamRuntimeNotifier(streamServiceURL)
	if !reconcilerOK || !businessOK || !mappingsOK || !pagerOK || !readerOK || notifier == nil || !getEnvBool("AI_EXECUTION_TERMINAL_ENABLED", false) || strings.TrimSpace(os.Getenv("AI_EXECUTION_TERMINAL_SECRET")) == "" {
		logger.Error("LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED requires AI_EXECUTION_TERMINAL_ENABLED, AI_EXECUTION_TERMINAL_SECRET, STREAM_SERVICE_URL and STREAM_SERVICE_WEBHOOK_SECRET")
		os.Exit(1)
	}
	converger, err := usecase.NewTerminalConverger(notifier, business, mappings, reconciler, logger)
	var scanner *usecase.ConvergenceScanner
	if err == nil {
		scanner, err = usecase.NewConvergenceScanner(usecase.ConvergenceScannerConfig{
			Interval:    config.GetEnvDuration("TERMINAL_CONVERGENCE_INTERVAL", 10*time.Second),
			PageSize:    config.GetEnvInt("TERMINAL_CONVERGENCE_PAGE_SIZE", 200),
			Concurrency: config.GetEnvInt("TERMINAL_CONVERGENCE_CONCURRENCY", 8),
			ReadTimeout: config.GetEnvDuration("TERMINAL_CONVERGENCE_READ_TIMEOUT", usecase.DefaultExecutionProbeTimeout),
			Logger:      logger,
		}, pager, reader, converger)
	}
	if err != nil {
		logger.Error("terminal convergence could not be built", "error", err)
		os.Exit(1)
	}
	logger.Info("P0 business convergence enabled")
	return converger, scanner
}

func aiRuntimeViewerToken() string {
	return firstNonEmptyString(os.Getenv("AI_RUNTIME_VIEWER_TOKEN"), os.Getenv("AI_RUNTIME_API_KEY"))
}

func buildLiveAvatar(
	repo domain.LiveAvatarSessionRepository,
	voiceRepo domain.TTSVoiceProfileRepository,
	runtimeSessions domain.AIRuntimeSessionRepository,
	logger *slog.Logger,
) (domain.LiveAvatarControlUsecase, domain.TTSVoiceProfileUsecase, *usecase.TTSVoiceProfileReconciler, func()) {
	enabled := getEnvBool("LIVEAVATAR_ENABLED", false)
	sandboxDefault := getEnvBool(
		"LIVEAVATAR_SANDBOX_DEFAULT",
		!strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production"),
	)
	apiKey := strings.TrimSpace(os.Getenv("LIVEAVATAR_API_KEY"))
	llmAPIKey := strings.TrimSpace(os.Getenv("LIVEAVATAR_LLM_API_KEY"))
	ttsAPIKey := strings.TrimSpace(os.Getenv("LIVEAVATAR_TTS_API_KEY"))
	ttsProvider := config.GetEnv("LIVEAVATAR_TTS_PROVIDER", "openai-compatible")
	ttsBaseURL := os.Getenv("LIVEAVATAR_TTS_BASE_URL")
	pipelineTimeout := config.GetEnvDuration("LIVEAVATAR_PIPELINE_TIMEOUT", 45*time.Second)
	voiceOperationLease := config.GetEnvDuration("TTS_VOICE_OPERATION_LEASE", pipelineTimeout+30*time.Second)
	if voiceOperationLease < pipelineTimeout+10*time.Second {
		voiceOperationLease = pipelineTimeout + 10*time.Second
	}
	maxReferenceWAVBytes := int64(config.GetEnvInt("LIVEAVATAR_TTS_MAX_REFERENCE_WAV_BYTES", 1<<20))

	var provider usecase.LiveAvatarProvider
	if apiKey != "" {
		client, err := usecase.NewLiveAvatarClient(usecase.LiveAvatarClientOptions{
			BaseURL: config.GetEnv("LIVEAVATAR_API_BASE_URL", "https://api.liveavatar.com"),
			APIKey:  apiKey,
			Timeout: config.GetEnvDuration("LIVEAVATAR_API_TIMEOUT", 20*time.Second),
		})
		if err != nil {
			if enabled {
				logger.Error("LiveAvatar provider configuration is invalid", "error", err)
				os.Exit(1)
			}
			logger.Warn("LiveAvatar provider is not configured", "error", err)
		} else {
			provider = client
		}
	}

	pipeline, pipelineErr := usecase.NewOpenAICompatibleLiveAvatarPipeline(usecase.LiveAvatarPipelineOptions{
		LLMBaseURL: os.Getenv("LIVEAVATAR_LLM_BASE_URL"),
		LLMAPIKey:  llmAPIKey,
		LLMModel:   os.Getenv("LIVEAVATAR_LLM_MODEL"),
		SystemPrompt: config.GetEnv(
			"LIVEAVATAR_LLM_SYSTEM_PROMPT",
			"Bạn là KOL AI của Livento. Trả lời tự nhiên, ngắn gọn, trung thực và không bịa thông tin sản phẩm.",
		),
		TTSProvider:       ttsProvider,
		TTSBaseURL:        ttsBaseURL,
		TTSAPIKey:         ttsAPIKey,
		TTSModel:          os.Getenv("LIVEAVATAR_TTS_MODEL"),
		ElevenLabsBaseURL: config.GetEnv("LIVEAVATAR_ELEVENLABS_BASE_URL", "https://api.elevenlabs.io"),
		ElevenLabsAPIKey:  os.Getenv("LIVEAVATAR_ELEVENLABS_API_KEY"),
		ElevenLabsVoiceID: os.Getenv("LIVEAVATAR_ELEVENLABS_VOICE_ID"),
		ElevenLabsModelID: config.GetEnv("LIVEAVATAR_ELEVENLABS_MODEL_ID", "eleven_flash_v2_5"),
		ElevenLabsSpeed:   config.GetEnvFloat("LIVEAVATAR_ELEVENLABS_SPEED", 1.15),
		Timeout:           pipelineTimeout,
		MaxPCMBytes:       int64(config.GetEnvInt("LIVEAVATAR_TTS_MAX_PCM_BYTES", 16<<20)),
	})
	if pipelineErr != nil {
		if enabled {
			logger.Error("LiveAvatar custom LLM/TTS configuration is invalid", "error", pipelineErr)
			os.Exit(1)
		}
		logger.Warn("LiveAvatar custom LLM/TTS pipeline is not configured", "error", pipelineErr)
		pipeline = nil
	}
	providerConfigured := apiKey != "" && provider != nil
	if enabled && !providerConfigured {
		logger.Error("LiveAvatar is enabled but the provider API key is missing or invalid")
		os.Exit(1)
	}
	if enabled && (pipeline == nil || !pipeline.TTSConfigured()) {
		logger.Warn("LiveAvatar renderer can start, but speech is unavailable until TTS is configured")
	}
	if enabled && (pipeline == nil || !pipeline.LLMConfigured()) {
		logger.Info("LiveAvatar chat is unavailable until the optional LLM is configured")
	}

	var ttsVoiceClient usecase.TTSVoiceProviderClient
	if strings.EqualFold(strings.TrimSpace(ttsProvider), domain.TTSVoiceProviderAIRuntimeV1) {
		client, err := usecase.NewAIRuntimeTTSVoiceClient(usecase.AIRuntimeTTSVoiceClientOptions{
			BaseURL: ttsBaseURL,
			APIKey:  ttsAPIKey,
			Timeout: pipelineTimeout,
		})
		if err != nil {
			if enabled {
				logger.Error("AI Runtime TTS voice profile configuration is invalid", "error", err)
				os.Exit(1)
			}
			logger.Warn("AI Runtime TTS voice profile management is unavailable", "error", err)
		} else if client.Configured() {
			ttsVoiceClient = client
		}
	}
	ttsVoiceProfiles := usecase.NewTTSVoiceProfileUsecase(
		voiceRepo,
		ttsVoiceClient,
		usecase.TTSVoiceProfileOptions{
			MaxReferenceWAVBytes: maxReferenceWAVBytes,
			OperationLease:       voiceOperationLease,
			WorkerID:             config.GetEnv("HOSTNAME", "ai-connector"),
		},
	)
	ttsVoiceReconciler := usecase.NewTTSVoiceProfileReconciler(
		voiceRepo,
		ttsVoiceClient,
		usecase.TTSVoiceProfileReconcilerOptions{
			WorkerID:    config.GetEnv("HOSTNAME", "ai-connector"),
			Interval:    config.GetEnvDuration("TTS_VOICE_RECONCILE_INTERVAL", 15*time.Second),
			Lease:       voiceOperationLease,
			BatchSize:   config.GetEnvInt("TTS_VOICE_RECONCILE_BATCH_SIZE", 20),
			MaxAttempts: config.GetEnvInt("TTS_VOICE_RECONCILE_MAX_ATTEMPTS", 12),
			Logger:      logger,
		},
	)

	observer := usecase.RepositoryLiveAvatarTransportObserver{Repo: repo, Logger: logger}
	manager := usecase.NewLiveAvatarSocketManager(usecase.LiveAvatarSocketManagerOptions{
		ConnectTimeout:    config.GetEnvDuration("LIVEAVATAR_WS_CONNECT_TIMEOUT", 20*time.Second),
		KeepAliveInterval: config.GetEnvDuration("LIVEAVATAR_WS_KEEPALIVE_INTERVAL", 2*time.Minute),
		AllowedHostSuffixes: config.GetEnvSlice(
			"LIVEAVATAR_ALLOWED_WS_HOST_SUFFIXES",
			[]string{".liveavatar.com", ".livekit.cloud"},
			",",
		),
		AllowInsecureLocal: getEnvBool("LIVEAVATAR_ALLOW_INSECURE_LOCAL_WS", false) &&
			!strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production"),
		Observer: observer,
		Logger:   logger,
	})
	control := usecase.NewLiveAvatarControlUsecase(
		repo,
		provider,
		manager,
		pipeline,
		usecase.LiveAvatarControlOptions{
			Enabled:         enabled,
			Configured:      providerConfigured,
			SandboxDefault:  sandboxDefault,
			SandboxAvatarID: config.GetEnv("LIVEAVATAR_SANDBOX_AVATAR_ID", domain.LiveAvatarSandboxAvatarID),
			DefaultAvatarID: os.Getenv("LIVEAVATAR_DEFAULT_AVATAR_ID"),
			MaxTextBytes:    config.GetEnvInt("LIVEAVATAR_MAX_TEXT_BYTES", 5000),
			Logger:          logger,
			VoiceProfiles:   voiceRepo,
			P0Sessions:      runtimeSessions,
		},
	)
	logger.Info("LiveAvatar LITE integration initialized",
		"enabled", enabled,
		"configured", providerConfigured,
		"sandbox_default", sandboxDefault,
		"production_avatar_configured", strings.TrimSpace(os.Getenv("LIVEAVATAR_DEFAULT_AVATAR_ID")) != "",
	)
	return control, ttsVoiceProfiles, ttsVoiceReconciler, manager.CloseAll
}

func buildAIContextBuilder(repo domain.AIContextRepository, logger *slog.Logger) usecase.LiveChatAIContextBuilder {
	if !getEnvBool("AI_CONTEXT_ENABLED", true) {
		logger.Info("AI product/viewer context builder disabled")
		return nil
	}
	logger.Info("AI product/viewer context builder enabled")
	return usecase.NewDefaultLiveChatAIContextBuilder(repo, usecase.AIContextBuilderOptions{
		MaxProducts:        getEnvInt("AI_CONTEXT_MAX_PRODUCTS", 5),
		ClaimsPerProduct:   getEnvInt("AI_CONTEXT_CLAIMS_PER_PRODUCT", 6),
		VariantsPerProduct: getEnvInt("AI_CONTEXT_VARIANTS_PER_PRODUCT", 4),
		ViewerSignalLimit:  getEnvInt("AI_CONTEXT_VIEWER_SIGNAL_LIMIT", 5),
		SnapshotTTL:        config.GetEnvDuration("AI_CONTEXT_SNAPSHOT_TTL", 30*24*time.Hour),
	})
}

func buildBudgetGuard(logger *slog.Logger) *usecase.BudgetGuard {
	if !getEnvBool("BUDGET_POLICY_ENABLED", true) {
		logger.Warn("AI budget policy enforcement disabled")
		return nil
	}
	rates := usecase.BudgetCostRates{
		BaseRequestMicros:      int64(config.GetEnvInt("BUDGET_ESTIMATE_BASE_REQUEST_MICROS", 500)),
		TextPerThousandMicros:  int64(config.GetEnvInt("BUDGET_ESTIMATE_TEXT_1K_MICROS", 2_000)),
		AudioPerSecondMicros:   int64(config.GetEnvInt("BUDGET_ESTIMATE_AUDIO_SECOND_MICROS", 20_000)),
		VideoPerSecondMicros:   int64(config.GetEnvInt("BUDGET_ESTIMATE_VIDEO_SECOND_MICROS", 100_000)),
		ImagePerItemMicros:     int64(config.GetEnvInt("BUDGET_ESTIMATE_IMAGE_MICROS", 40_000)),
		FramesPerSecondMicros:  int64(config.GetEnvInt("BUDGET_ESTIMATE_FRAMES_SECOND_MICROS", 30_000)),
		RuntimePerSecondMicros: int64(config.GetEnvInt("BUDGET_ESTIMATE_RUNTIME_SECOND_MICROS", 0)),
	}
	client := usecase.NewHTTPBudgetPolicyClient(
		config.GetEnv("USAGE_SERVICE_URL", "http://usage-service:8008"),
		config.GetEnv("BUDGET_INTERNAL_SECRET", ""),
		config.GetEnvDuration("BUDGET_SERVICE_TIMEOUT", 3*time.Second),
	)
	failOpenDefault := !strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production")
	failOpen := getEnvBool("BUDGET_FAIL_OPEN", failOpenDefault)
	logger.Info("AI budget policy enforcement enabled", "fail_open", failOpen)
	return usecase.NewBudgetGuard(client, usecase.NewBudgetEstimator(rates), failOpen, logger)
}

func buildAIWebhookPublisher(logger *slog.Logger) (usecase.AIWebhookEventPublisher, func()) {
	if !getEnvBool("AI_WEBHOOK_EVENT_PUBLISHING_ENABLED", false) {
		return usecase.NewNoopAIWebhookEventPublisher(logger), func() {}
	}
	producer := eventbus.NewProducer(config.LoadKafkaConfig(), logger)
	return producer, func() {
		if err := producer.Close(); err != nil {
			logger.Warn("failed to close AI webhook event publisher", "error", err)
		}
	}
}

func startChatConsumers(ctx context.Context, handler *usecase.LiveChatInputUsecase, logger *slog.Logger) []*eventbus.Consumer {
	if !getEnvBool("AI_CHAT_CONSUMER_ENABLED", true) {
		logger.Info("AI chat consumer disabled")
		return nil
	}

	kafkaCfg := config.LoadKafkaConfig()
	kafkaCfg.GroupID = config.GetEnv("AI_CHAT_CONSUMER_GROUP_ID", "ai-connector-chat-runtime")
	topics := config.GetEnvSlice("AI_CHAT_CONSUMER_TOPICS", []string{domain.TopicChatMessageApproved}, ",")
	if err := validateAIChatConsumerTopics(config.GetEnv("APP_ENV", "development"), topics); err != nil {
		logger.Error("invalid AI chat consumer configuration", "error", err)
		os.Exit(1)
	}
	consumerHandler := aiconsumer.NewChatMessageConsumer(handler, logger)

	consumers := make([]*eventbus.Consumer, 0, len(topics))
	for _, topic := range topics {
		topic = strings.TrimSpace(topic)
		if topic == "" {
			continue
		}
		consumer := eventbus.NewConsumer(kafkaCfg, topic, consumerHandler.Handle, logger)
		consumers = append(consumers, consumer)
		go func(topic string, consumer *eventbus.Consumer) {
			if err := consumer.Start(ctx); err != nil && ctx.Err() == nil {
				logger.Error("AI chat consumer stopped", "topic", topic, "error", err)
			}
		}(topic, consumer)
		logger.Info("AI chat consumer started", "topic", topic, "group_id", kafkaCfg.GroupID)
	}
	return consumers
}

// validateAIChatConsumerTopics refuses the unmoderated raw chat topic in every
// environment (P0-FB-015 F1): P0 Facebook development runs are not production,
// and no viewer text may reach a session except through the moderated approved
// topic. Production can never opt in; a non-production run must opt in
// explicitly with AI_CHAT_CONSUMER_ALLOW_RAW_TOPIC=true. Events from the raw
// topic are additionally skipped per event as unsupported_event_type.
func validateAIChatConsumerTopics(appEnv string, topics []string) error {
	production := strings.EqualFold(strings.TrimSpace(appEnv), "production")
	if !production && getEnvBool("AI_CHAT_CONSUMER_ALLOW_RAW_TOPIC", false) {
		return nil
	}
	for _, topic := range topics {
		switch strings.TrimSpace(topic) {
		case domain.TopicChatMessageReceived, domain.TopicChatMessageReceivedAlias:
			return fmt.Errorf("AI chat consumer cannot subscribe to unmoderated topic %q (production never; other environments need AI_CHAT_CONSUMER_ALLOW_RAW_TOPIC=true)", strings.TrimSpace(topic))
		}
	}
	return nil
}

func closeChatConsumers(consumers []*eventbus.Consumer, logger *slog.Logger) {
	for _, consumer := range consumers {
		if err := consumer.Close(); err != nil {
			logger.Warn("failed to close AI chat consumer", "error", err)
		}
	}
}

func consumerGroupsReady(groups ...[]*eventbus.Consumer) error {
	for _, consumers := range groups {
		for _, consumer := range consumers {
			if consumer == nil {
				continue
			}
			if err := consumer.Ready(); err != nil {
				return err
			}
		}
	}
	return nil
}

// newStreamRuntimeNotifier returns nil unless both the stream-service URL and
// its internal callback secret are configured.
func newStreamRuntimeNotifier(streamServiceURL string) *usecase.HTTPStreamRuntimeNotifier {
	secret := strings.TrimSpace(os.Getenv("STREAM_SERVICE_WEBHOOK_SECRET"))
	if strings.TrimSpace(streamServiceURL) == "" || secret == "" {
		return nil
	}
	return usecase.NewHTTPStreamRuntimeNotifier(
		streamServiceURL,
		secret,
		config.GetEnvDuration("STREAM_SERVICE_RUNTIME_TIMEOUT", 10*time.Second),
	)
}

func startRuntimeLifecycleConsumers(
	ctx context.Context,
	control domain.AIRuntimeControlUsecase,
	catalogPreparer usecase.RuntimeCatalogPreparer,
	scriptBinder usecase.MerchantScriptBinder,
	sessions domain.AIRuntimeSessionRepository,
	streamServiceURL string,
	logger *slog.Logger,
) []*eventbus.Consumer {
	if !getEnvBool("AI_RUNTIME_LIFECYCLE_CONSUMER_ENABLED", true) {
		logger.Info("AI runtime lifecycle consumer disabled")
		return nil
	}
	if strings.TrimSpace(streamServiceURL) == "" {
		logger.Warn("AI runtime lifecycle consumer disabled without STREAM_SERVICE_URL")
		return nil
	}
	notifier := newStreamRuntimeNotifier(streamServiceURL)
	if notifier == nil {
		logger.Error("AI runtime lifecycle consumer disabled without STREAM_SERVICE_WEBHOOK_SECRET")
		if strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production") {
			os.Exit(1)
		}
		return nil
	}
	handler := usecase.NewRuntimeLifecycleConsumer(control, notifier, usecase.RuntimeLifecycleOptions{
		IsSandbox:       getEnvBool("AI_RUNTIME_SESSION_SANDBOX", !strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production")),
		CatalogPreparer: catalogPreparer,
		Sessions:        sessions,
		Logger:          logger,
		Binder:          scriptBinder,

		ConsumeEmergencyStopped: getEnvBool("LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED", false),
	})
	kafkaCfg := config.LoadKafkaConfig()
	kafkaCfg.GroupID = config.GetEnv("AI_RUNTIME_LIFECYCLE_CONSUMER_GROUP_ID", "ai-connector-runtime-lifecycle")
	defaultTopics := []string{
		usecase.TopicStreamPrepareRequested,
		usecase.TopicStreamStopRequested,
		usecase.TopicStreamEnded,
		usecase.TopicStreamCanceled,
		usecase.TopicStreamFailed,
	}
	if getEnvBool("LIVENTO_P0_BUSINESS_CONVERGENCE_ENABLED", false) {
		defaultTopics = append(defaultTopics, usecase.TopicStreamEmergencyStopped)
	}
	topics := config.GetEnvSlice("AI_RUNTIME_LIFECYCLE_TOPICS", defaultTopics, ",")

	consumers := make([]*eventbus.Consumer, 0, len(topics))
	for _, topic := range topics {
		topic = strings.TrimSpace(topic)
		if topic == "" {
			continue
		}
		consumer := eventbus.NewConsumer(kafkaCfg, topic, handler.Handle, logger)
		consumers = append(consumers, consumer)
		go func(topic string, consumer *eventbus.Consumer) {
			if err := consumer.Start(ctx); err != nil && ctx.Err() == nil {
				logger.Error("AI runtime lifecycle consumer stopped", "topic", topic, "error", err)
			}
		}(topic, consumer)
		logger.Info("AI runtime lifecycle consumer started", "topic", topic, "group_id", kafkaCfg.GroupID)
	}
	return consumers
}

func resolveAIRuntimeCallbackURL() string {
	if value := strings.TrimSpace(os.Getenv("AI_RUNTIME_CALLBACK_URL")); value != "" {
		return value
	}
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("AI_CONNECTOR_PUBLIC_URL")), "/")
	if baseURL == "" {
		return ""
	}
	return baseURL + "/webhooks/ai/events/"
}

// runOrderTrackingSweep enforces order-tracking retention hourly: person keys and secrets 24 h after the session
// ended, results 90 days after tracking started.
func runOrderTrackingSweep(ctx context.Context, repo domain.OrderTrackingRepository, logger *slog.Logger) {
	if ok, err := repo.CanSweepOrderTracking(ctx); err != nil || !ok {
		logger.Error("order tracking retention sweep cannot run: the service database role lacks EXECUTE on order_tracking_sweep_v1(timestamptz); person keys and expired results will NOT be purged (see docs/runbooks/order-comment-tracking.md)",
			"error", err)
	}
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		counts, err := repo.SweepOrderTracking(ctx, time.Now())
		switch {
		case err != nil && ctx.Err() == nil:
			logger.Warn("order tracking retention sweep failed", "error", err)
		case err == nil:
			logger.Info("order tracking retention sweep", "claims_deleted", counts.ClaimsDeleted,
				"secrets_cleared", counts.SecretsCleared, "results_deleted", counts.ResultsDeleted)
		}
		if closers, ok := repo.(domain.OrderCloserRepository); ok {
			purgeExpiredOrderClosers(ctx, closers, time.Now(), logger)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

const (
	orderCloserPurgeBatch      = 1000
	orderCloserPurgeMaxBatches = 20 // per tick; a larger backlog drains over the next hourly ticks
)

// purgeExpiredOrderClosers deletes closer identities 90 days after they were first recorded, in bounded batches.
func purgeExpiredOrderClosers(ctx context.Context, closers domain.OrderCloserRepository, now time.Time, logger *slog.Logger) {
	var total int64
	for range orderCloserPurgeMaxBatches {
		n, err := closers.SweepOrderClosers(ctx, now, orderCloserPurgeBatch)
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("order closer retention purge failed", "error", err)
			}
			return
		}
		total += n
		if n < orderCloserPurgeBatch {
			break
		}
	}
	if total > 0 {
		logger.Info("order closer retention purge", "deleted", total)
	}
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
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

func getEnvInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return value
}
