package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/platform-connector-service/internal/credential"
	httpdelivery "github.com/livento/livento/cmd/platform-connector-service/internal/delivery/http"
	"github.com/livento/livento/cmd/platform-connector-service/internal/facebookapi"
	"github.com/livento/livento/cmd/platform-connector-service/internal/repository"
	"github.com/livento/livento/cmd/platform-connector-service/internal/twitchapi"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/cmd/platform-connector-service/internal/youtubeapi"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/httpserver"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"
	"github.com/livento/livento/pkg/tiktok"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	logger.Info("starting platform-connector-service", "version", version)

	dbCfg := config.LoadDatabaseConfig()
	jwtCfg := config.LoadJWTConfig()
	tiktokCfg := config.LoadTikTokOAuthConfig()
	webhookCfg := config.LoadPlatformWebhookConfig()
	port := config.GetEnv("PORT", "8005")
	stopTracing, err := observability.BootstrapTracing(rootCtx, "platform-connector-service", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	dbCtx, cancelDB := context.WithTimeout(rootCtx, 10*time.Second)
	dbPool, err := database.NewPostgresPool(dbCtx, dbCfg)
	cancelDB()
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer database.Close(dbPool)

	var tiktokClient *tiktok.Client
	if tiktokCfg.ClientKey != "" && tiktokCfg.ClientSecret != "" {
		tiktokClient = tiktok.NewClient(tiktokCfg.ClientKey, tiktokCfg.ClientSecret)
		if tiktokCfg.BaseURL != "" {
			tiktokClient.BaseURL = tiktokCfg.BaseURL
		}
		tiktokClient.ConfigureOAuth(tiktokCfg.RedirectURI, tiktokCfg.Scopes, tiktokCfg.AuthorizationURL)
		logger.Info("TikTok OAuth client initialized")
	} else {
		logger.Warn("TikTok credentials not configured — OAuth and webhook verification disabled")
	}

	credentialKeyring, err := credential.NewKeyring(
		config.GetEnv("PLATFORM_TOKEN_ENCRYPTION_KEY_ID", "v1"),
		config.GetEnv("PLATFORM_TOKEN_ENCRYPTION_KEY", ""),
		config.GetEnv("PLATFORM_TOKEN_ENCRYPTION_PREVIOUS_KEYS", ""),
	)
	if err != nil {
		logger.Error("invalid platform credential encryption configuration", "error", err)
		os.Exit(1)
	}
	if !credentialKeyring.Configured() {
		logger.Warn("platform credential encryption is not configured — OAuth token writes are disabled")
	}

	platformRepo := repository.NewPostgresPlatformRepository(dbPool, credentialKeyring)
	broadcastDestinationRepo := repository.NewPostgresBroadcastDestinationRepository(dbPool, credentialKeyring)
	broadcastDestinationService := usecase.NewBroadcastDestinationService(
		broadcastDestinationRepo,
		usecase.BroadcastDestinationOptions{
			AllowedHostSuffixes: usecase.ParseBroadcastHostAllowlist(config.GetEnv("BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES", "")),
			StrictHostAllowlist: strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production"),
		},
	)
	broadcastDestinationHandler := httpdelivery.NewBroadcastDestinationHandler(
		broadcastDestinationService,
		jwtCfg,
		config.GetEnv("PLATFORM_CONNECTOR_INTERNAL_SECRET", ""),
	)
	facebookCommentAccessPolicy := usecase.LoadFacebookCommentAccessPolicy()
	integrationService := usecase.NewPlatformIntegrationService(platformRepo, usecase.LoadPlatformRuntimeConfig(), nil)
	integrationHandler := httpdelivery.NewPlatformIntegrationHandler(integrationService, jwtCfg)
	platformOAuthService := usecase.NewPlatformOAuthService(
		platformRepo,
		usecase.LoadPlatformOAuthProviders(),
		usecase.PlatformOAuthOptions{
			StateSecret: config.GetEnv("PLATFORM_OAUTH_STATE_SECRET", tiktokCfg.OAuthStateSecret),
			AllowedRedirectOrigins: config.GetEnvSlice(
				"PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS",
				[]string{config.GetEnv("PUBLIC_WEB_URL", "")},
				",",
			),
			AppEnvironment:                 config.GetEnv("APP_ENV", "development"),
			CredentialEncryptionConfigured: credentialKeyring.Configured(),
			FacebookCommentAccessPolicy:    facebookCommentAccessPolicy,
		},
		nil,
	)
	platformOAuthHandler := httpdelivery.NewPlatformOAuthHandler(platformOAuthService, jwtCfg)
	facebookLiveBindingRepository := repository.NewPostgresFacebookLiveBindingRepository(dbPool, credentialKeyring)
	facebookLiveAccessPolicy := usecase.LoadFacebookLiveAccessPolicy()
	var facebookLiveLifecycle *usecase.FacebookLiveLifecycle
	facebookLiveVersion := strings.Trim(config.GetEnv("FACEBOOK_GRAPH_API_VERSION", ""), "/ ")
	if facebookLiveVersion != "" {
		facebookLiveBaseURL := config.GetEnv("FACEBOOK_GRAPH_API_BASE_URL", "")
		officialFacebookLiveBaseURL := "https://graph.facebook.com/" + facebookLiveVersion
		if strings.TrimSpace(facebookLiveBaseURL) == "" {
			facebookLiveBaseURL = officialFacebookLiveBaseURL
		}
		if strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production") && facebookLiveBaseURL != officialFacebookLiveBaseURL {
			logger.Error("production Facebook Live lifecycle must use the official versioned Graph API endpoint", "error_kind", "facebook_api_endpoint")
		} else if facebookLiveClient, clientErr := facebookapi.NewClient(facebookapi.Config{BaseURL: facebookLiveBaseURL}); clientErr != nil {
			logger.Error("invalid Facebook Live Graph API configuration", "error_kind", "facebook_api_endpoint")
		} else {
			facebookLiveLifecycle = usecase.NewFacebookLiveLifecycle(
				facebookLiveBindingRepository,
				platformRepo,
				platformOAuthService,
				facebookLiveClient,
				facebookLiveAccessPolicy,
				nil,
			).WithIngestPolicy(
				usecase.ParseBroadcastHostAllowlist(config.GetEnv("FACEBOOK_LIVE_INGEST_HOST_SUFFIXES", "")),
				config.GetEnv("FACEBOOK_LIVE_AI_DISCLOSURE_TEXT", ""),
			)
		}
	}
	facebookLiveLifecycleHandler := httpdelivery.NewFacebookLiveLifecycleHandler(facebookLiveLifecycle, jwtCfg)
	facebookLiveInternalHandler := httpdelivery.NewFacebookLiveInternalHandler(facebookLiveLifecycle, config.GetEnv("PLATFORM_CONNECTOR_INTERNAL_SECRET", ""))
	tiktokUsecase := usecase.NewTikTokUsecaseWithOptions(platformRepo, tiktokClient, logger, nil, usecase.TikTokOptions{
		OAuthStateSecret:               tiktokCfg.OAuthStateSecret,
		LiveEmbedDomain:                tiktokCfg.LiveEmbedDomain,
		LiveEmbedApproved:              tiktokCfg.LiveEmbedApproved,
		LiveRTMPEnabled:                tiktokCfg.LiveRTMPEnabled,
		CredentialEncryptionConfigured: credentialKeyring.Configured(),
	})
	tiktokHandler := httpdelivery.NewTikTokHandler(tiktokUsecase, jwtCfg)
	startupCtx, startupCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer startupCancel()

	redisClient, err := database.NewRedisClient(startupCtx, config.LoadRedisConfig())
	if err != nil {
		logger.Error("Failed to connect Redis", "error", err)
		os.Exit(1)
	}
	defer redisClient.Close()

	producer := eventbus.NewProducer(config.LoadKafkaConfig(), logger)
	defer producer.Close()
	workerErrCh := make(chan error, 6)

	commentInboxRepository := repository.NewPostgresCommentInboxRepository(dbPool)
	liveCommentBindingRepository := repository.NewPostgresLiveCommentBindingRepository(dbPool)
	commentReadinessService := usecase.NewSessionCommentReadinessService(
		repository.NewPostgresSessionCommentReadinessRepository(dbPool),
		nil,
	)
	commentReadinessHandler := httpdelivery.NewSessionCommentReadinessHandler(commentReadinessService, jwtCfg)
	ingestionUsecase := usecase.NewIngestionUsecaseWithCommentInbox(
		repository.NewRedisDeduper(redisClient),
		producer,
		commentInboxRepository,
		config.GetEnvDuration("CHAT_DEDUP_TTL", 24*time.Hour),
		config.GetEnvDuration("MEDIA_JOB_DEDUP_TTL", 24*time.Hour),
	)
	commentRelayService, err := usecase.NewCommentRelayService(
		repository.NewPostgresCommentRelayGrantRepository(dbPool),
		repository.NewRedisCommentRelayRateLimiter(redisClient),
		ingestionUsecase,
		usecase.CommentRelayOptions{
			DefaultTTL:         config.GetEnvDuration("COMMENT_RELAY_DEFAULT_TTL", 4*time.Hour),
			MinTTL:             config.GetEnvDuration("COMMENT_RELAY_MIN_TTL", 15*time.Minute),
			MaxTTL:             config.GetEnvDuration("COMMENT_RELAY_MAX_TTL", 12*time.Hour),
			MaxActiveGrants:    config.GetEnvInt("COMMENT_RELAY_MAX_ACTIVE_GRANTS", 3),
			RateLimitPerSecond: config.GetEnvInt("COMMENT_RELAY_RATE_LIMIT_PER_SECOND", 25),
			RateLimitPerMinute: config.GetEnvInt("COMMENT_RELAY_RATE_LIMIT_PER_MINUTE", 600),
		},
	)
	if err != nil {
		logger.Error("invalid comment relay configuration", "error", err)
		os.Exit(1)
	}
	commentRelayHandler := httpdelivery.NewCommentRelayHandler(commentRelayService, jwtCfg)
	commentDispatcherEnabled := config.GetEnvBool("COMMENT_DISPATCHER_ENABLED", true)
	var commentDispatcher *usecase.CommentDispatcher
	var commentDispatcherDone chan struct{}
	if commentDispatcherEnabled {
		dispatcherDefaults := usecase.DefaultCommentDispatcherOptions()
		dispatcherOptions := usecase.CommentDispatcherOptions{
			BatchSize:      config.GetEnvInt("COMMENT_DISPATCHER_BATCH_SIZE", dispatcherDefaults.BatchSize),
			WorkerCount:    config.GetEnvInt("COMMENT_DISPATCHER_WORKER_COUNT", dispatcherDefaults.WorkerCount),
			MaxAttempts:    config.GetEnvInt("COMMENT_DISPATCHER_MAX_ATTEMPTS", dispatcherDefaults.MaxAttempts),
			PollInterval:   config.GetEnvDuration("COMMENT_DISPATCHER_POLL_INTERVAL", dispatcherDefaults.PollInterval),
			RetryDelay:     config.GetEnvDuration("COMMENT_DISPATCHER_RETRY_DELAY", dispatcherDefaults.RetryDelay),
			LeaseDuration:  config.GetEnvDuration("COMMENT_DISPATCHER_LEASE_DURATION", dispatcherDefaults.LeaseDuration),
			PublishTimeout: config.GetEnvDuration("COMMENT_DISPATCHER_PUBLISH_TIMEOUT", dispatcherDefaults.PublishTimeout),
		}
		commentDispatcher, err = usecase.NewCommentDispatcher(commentInboxRepository, producer, logger, dispatcherOptions)
		if err != nil {
			logger.Error("invalid comment dispatcher configuration", "error", err)
			os.Exit(1)
		}
		commentDispatcherDone = make(chan struct{})
		go func() {
			defer close(commentDispatcherDone)
			if err := commentDispatcher.Run(rootCtx); err != nil {
				logger.Error("comment inbox dispatcher stopped unexpectedly", "error_kind", "dispatcher_lifecycle")
				workerErrCh <- fmt.Errorf("comment inbox dispatcher: %w", err)
			}
		}()
	} else {
		logger.Warn("comment inbox background dispatcher disabled")
	}

	youtubeCollectorEnabled := config.GetEnvBool("YOUTUBE_COMMENT_COLLECTOR_ENABLED", false)
	var youtubeCollector *usecase.YouTubeCommentCollector
	var youtubeCollectorDone chan struct{}
	if youtubeCollectorEnabled {
		if !commentDispatcherEnabled {
			logger.Error("YouTube comment collector requires the durable comment dispatcher")
			os.Exit(1)
		}
		if !credentialKeyring.Configured() {
			logger.Error("YouTube comment collector requires platform credential encryption")
			os.Exit(1)
		}
		if config.GetEnv("GOOGLE_CLIENT_ID", "") == "" || config.GetEnv("GOOGLE_CLIENT_SECRET", "") == "" {
			logger.Error("YouTube comment collector requires Google OAuth credentials")
			os.Exit(1)
		}
		youtubeClient, err := youtubeapi.NewClient(youtubeapi.Config{
			BaseURL: config.GetEnv("YOUTUBE_API_BASE_URL", ""),
		})
		if err != nil {
			logger.Error("invalid YouTube API configuration", "error_kind", "youtube_api_endpoint")
			os.Exit(1)
		}
		youtubeCollector = usecase.NewYouTubeCommentCollector(
			liveCommentBindingRepository,
			platformOAuthService,
			youtubeClient,
			ingestionUsecase,
			logger,
			usecase.YouTubeCommentCollectorOptions{
				Enabled:             true,
				WorkerID:            config.GetEnv("YOUTUBE_COMMENT_COLLECTOR_WORKER_ID", ""),
				ScanInterval:        config.GetEnvDuration("YOUTUBE_COMMENT_COLLECTOR_SCAN_INTERVAL", 2*time.Second),
				LeaseDuration:       config.GetEnvDuration("YOUTUBE_COMMENT_COLLECTOR_LEASE_DURATION", 5*time.Minute),
				RefreshBefore:       config.GetEnvDuration("YOUTUBE_COMMENT_COLLECTOR_REFRESH_BEFORE", 5*time.Minute),
				InitialHistoryGrace: config.GetEnvDuration("YOUTUBE_COMMENT_COLLECTOR_INITIAL_HISTORY_GRACE", 10*time.Second),
				DiscoveryRetry:      config.GetEnvDuration("YOUTUBE_COMMENT_COLLECTOR_DISCOVERY_RETRY", 15*time.Second),
				MinBackoff:          config.GetEnvDuration("YOUTUBE_COMMENT_COLLECTOR_MIN_BACKOFF", 2*time.Second),
				MaxBackoff:          config.GetEnvDuration("YOUTUBE_COMMENT_COLLECTOR_MAX_BACKOFF", 5*time.Minute),
				BindingScanLimit:    config.GetEnvInt("YOUTUBE_COMMENT_COLLECTOR_BINDING_SCAN_LIMIT", 100),
				BatchSize:           config.GetEnvInt("YOUTUBE_COMMENT_COLLECTOR_BATCH_SIZE", 20),
			},
			nil,
		)
		youtubeCollectorDone = make(chan struct{})
		go func() {
			defer close(youtubeCollectorDone)
			if err := youtubeCollector.Run(rootCtx); err != nil {
				logger.Error("YouTube comment collector stopped unexpectedly", "error_kind", "collector_lifecycle")
				workerErrCh <- fmt.Errorf("YouTube comment collector: %w", err)
			}
		}()
		logger.Info("YouTube official live comment collector enabled")
	} else {
		logger.Info("YouTube live comment collector disabled")
	}

	facebookCollectorEnabled := config.GetEnvBool("FACEBOOK_COMMENT_COLLECTOR_ENABLED", false)
	var facebookCollector *usecase.FacebookCommentCollector
	var facebookCollectorDone chan struct{}
	if facebookCollectorEnabled {
		if !commentDispatcherEnabled {
			logger.Error("Facebook comment collector requires the durable comment dispatcher")
			os.Exit(1)
		}
		if !credentialKeyring.Configured() {
			logger.Error("Facebook comment collector requires platform credential encryption")
			os.Exit(1)
		}
		if err := facebookCommentAccessPolicy.ConfigurationError(); err != nil {
			logger.Error("invalid Facebook comment access configuration", "error_kind", "facebook_comment_access", "error", err)
			os.Exit(1)
		}
		facebookVersion := strings.Trim(config.GetEnv("FACEBOOK_GRAPH_API_VERSION", ""), "/ ")
		if config.GetEnv("FACEBOOK_APP_ID", "") == "" || config.GetEnv("FACEBOOK_APP_SECRET", "") == "" || facebookVersion == "" {
			logger.Error("Facebook comment collector requires Meta app credentials and Graph API version")
			os.Exit(1)
		}
		facebookBaseURL := config.GetEnv("FACEBOOK_GRAPH_API_BASE_URL", "")
		officialFacebookBaseURL := "https://graph.facebook.com/" + facebookVersion
		if strings.TrimSpace(facebookBaseURL) == "" {
			facebookBaseURL = officialFacebookBaseURL
		}
		if strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production") && facebookBaseURL != officialFacebookBaseURL {
			logger.Error("production Facebook collector must use the official versioned Graph API endpoint", "error_kind", "facebook_api_endpoint")
			os.Exit(1)
		}
		facebookClient, err := facebookapi.NewClient(facebookapi.Config{BaseURL: facebookBaseURL})
		if err != nil {
			logger.Error("invalid Facebook Graph API configuration", "error_kind", "facebook_api_endpoint")
			os.Exit(1)
		}
		facebookCollector = usecase.NewFacebookCommentCollector(
			liveCommentBindingRepository,
			platformOAuthService,
			platformOAuthService,
			facebookClient,
			ingestionUsecase,
			logger,
			usecase.FacebookCommentCollectorOptions{
				Enabled:             true,
				WorkerID:            config.GetEnv("FACEBOOK_COMMENT_COLLECTOR_WORKER_ID", ""),
				ScanInterval:        config.GetEnvDuration("FACEBOOK_COMMENT_COLLECTOR_SCAN_INTERVAL", 3*time.Second),
				LeaseDuration:       config.GetEnvDuration("FACEBOOK_COMMENT_COLLECTOR_LEASE_DURATION", 5*time.Minute),
				RefreshBefore:       config.GetEnvDuration("FACEBOOK_COMMENT_COLLECTOR_REFRESH_BEFORE", 5*time.Minute),
				InitialHistoryGrace: config.GetEnvDuration("FACEBOOK_COMMENT_COLLECTOR_INITIAL_HISTORY_GRACE", 10*time.Second),
				MinBackoff:          config.GetEnvDuration("FACEBOOK_COMMENT_COLLECTOR_MIN_BACKOFF", 3*time.Second),
				MaxBackoff:          config.GetEnvDuration("FACEBOOK_COMMENT_COLLECTOR_MAX_BACKOFF", 5*time.Minute),
				BindingScanLimit:    config.GetEnvInt("FACEBOOK_COMMENT_COLLECTOR_BINDING_SCAN_LIMIT", 100),
				BatchSize:           config.GetEnvInt("FACEBOOK_COMMENT_COLLECTOR_BATCH_SIZE", 20),
			},
			nil,
		)
		facebookCollectorDone = make(chan struct{})
		go func() {
			defer close(facebookCollectorDone)
			if err := facebookCollector.Run(rootCtx); err != nil {
				logger.Error("Facebook comment collector stopped unexpectedly", "error_kind", "collector_lifecycle")
				workerErrCh <- fmt.Errorf("Facebook comment collector: %w", err)
			}
		}()
		logger.Info("Facebook official live comment collector enabled")
	} else {
		logger.Info("Facebook live comment collector disabled")
	}

	webhookUsecase := usecase.NewPlatformWebhookUsecaseWithBindings(
		platformRepo,
		liveCommentBindingRepository,
		ingestionUsecase,
		webhookCfg,
		logger,
		nil,
	)
	webhookHandler := httpdelivery.NewPlatformWebhookHandler(webhookUsecase)

	var tikTokWebhookRecovery *usecase.TikTokWebhookRecovery
	var tikTokWebhookRecoveryDone chan struct{}
	if config.GetEnvBool("TIKTOK_WEBHOOK_RECOVERY_ENABLED", true) {
		defaults := usecase.DefaultTikTokWebhookRecoveryOptions()
		tikTokWebhookRecovery, err = usecase.NewTikTokWebhookRecovery(platformRepo, logger, usecase.TikTokWebhookRecoveryOptions{
			PollInterval: config.GetEnvDuration("TIKTOK_WEBHOOK_RECOVERY_POLL_INTERVAL", defaults.PollInterval),
			BatchSize:    config.GetEnvInt("TIKTOK_WEBHOOK_RECOVERY_BATCH_SIZE", defaults.BatchSize),
			MaxAttempts:  config.GetEnvInt("TIKTOK_WEBHOOK_RECOVERY_MAX_ATTEMPTS", defaults.MaxAttempts),
		}, nil)
		if err != nil {
			logger.Error("invalid TikTok webhook recovery configuration", "error_kind", "webhook_recovery_configuration")
			os.Exit(1)
		}
		tikTokWebhookRecoveryDone = make(chan struct{})
		go func() {
			defer close(tikTokWebhookRecoveryDone)
			if err := tikTokWebhookRecovery.Run(rootCtx); err != nil {
				workerErrCh <- fmt.Errorf("TikTok webhook recovery: %w", err)
			}
		}()
		logger.Info("TikTok durable webhook recovery enabled")
	}

	var tikTokPublicationReconciler *usecase.TikTokPublicationReconciler
	var tikTokPublicationReconcilerDone chan struct{}
	if tiktokClient != nil && config.GetEnvBool("TIKTOK_PUBLICATION_RECONCILIATION_ENABLED", true) {
		tikTokPublicationReconciler = usecase.NewTikTokPublicationReconciler(platformRepo, tiktokUsecase, logger)
		tikTokPublicationReconcilerDone = make(chan struct{})
		go func() {
			defer close(tikTokPublicationReconcilerDone)
			if err := tikTokPublicationReconciler.Run(rootCtx); err != nil {
				workerErrCh <- fmt.Errorf("TikTok publication reconciliation: %w", err)
			}
		}()
		logger.Info("TikTok publication reconciliation enabled")
	}

	twitchEventSubEnabled := config.GetEnvBool("TWITCH_EVENTSUB_MANAGER_ENABLED", false)
	var twitchEventSubManager *usecase.TwitchEventSubManager
	var twitchEventSubDone chan struct{}
	if twitchEventSubEnabled {
		if !commentDispatcherEnabled {
			logger.Error("Twitch EventSub manager requires the durable comment dispatcher")
			os.Exit(1)
		}
		callbackURL := config.GetEnv("TWITCH_EVENTSUB_CALLBACK_URL", "")
		if strings.TrimSpace(callbackURL) == "" {
			callbackURL = strings.TrimRight(config.GetEnv("PUBLIC_BASE_URL", ""), "/") + "/api/v1/webhook/twitch"
		}
		twitchClient, err := twitchapi.NewClient(twitchapi.Config{
			ClientID:       config.GetEnv("TWITCH_CLIENT_ID", ""),
			ClientSecret:   config.GetEnv("TWITCH_CLIENT_SECRET", ""),
			EventSubSecret: webhookCfg.TwitchEventSubSecret,
			CallbackURL:    callbackURL,
			BotUserID:      config.GetEnv("TWITCH_CHAT_BOT_USER_ID", ""),
			HelixBaseURL:   config.GetEnv("TWITCH_HELIX_BASE_URL", ""),
			TokenURL:       config.GetEnv("TWITCH_TOKEN_URL", ""),
		})
		if err != nil {
			logger.Error("invalid Twitch EventSub configuration", "error_kind", "twitch_eventsub_configuration")
			os.Exit(1)
		}
		defaults := usecase.DefaultTwitchEventSubManagerOptions()
		twitchEventSubManager, err = usecase.NewTwitchEventSubManager(
			liveCommentBindingRepository,
			twitchClient,
			logger,
			usecase.TwitchEventSubManagerOptions{
				Enabled:          true,
				WorkerID:         config.GetEnv("TWITCH_EVENTSUB_WORKER_ID", ""),
				ScanInterval:     config.GetEnvDuration("TWITCH_EVENTSUB_SCAN_INTERVAL", defaults.ScanInterval),
				LeaseDuration:    config.GetEnvDuration("TWITCH_EVENTSUB_LEASE_DURATION", defaults.LeaseDuration),
				PendingCheck:     config.GetEnvDuration("TWITCH_EVENTSUB_PENDING_CHECK", defaults.PendingCheck),
				MinBackoff:       config.GetEnvDuration("TWITCH_EVENTSUB_MIN_BACKOFF", defaults.MinBackoff),
				MaxBackoff:       config.GetEnvDuration("TWITCH_EVENTSUB_MAX_BACKOFF", defaults.MaxBackoff),
				BindingScanLimit: config.GetEnvInt("TWITCH_EVENTSUB_BINDING_SCAN_LIMIT", defaults.BindingScanLimit),
				BatchSize:        config.GetEnvInt("TWITCH_EVENTSUB_BATCH_SIZE", defaults.BatchSize),
			},
			nil,
		)
		if err != nil {
			logger.Error("invalid Twitch EventSub manager options", "error_kind", "twitch_eventsub_configuration")
			os.Exit(1)
		}
		twitchEventSubDone = make(chan struct{})
		go func() {
			defer close(twitchEventSubDone)
			if err := twitchEventSubManager.Run(rootCtx); err != nil {
				logger.Error("Twitch EventSub manager stopped unexpectedly", "error_kind", "twitch_eventsub_lifecycle")
				workerErrCh <- fmt.Errorf("Twitch EventSub manager: %w", err)
			}
		}()
		logger.Info("Twitch official EventSub live comment manager enabled")
	} else {
		logger.Info("Twitch EventSub live comment manager disabled")
	}
	platformAdapterRouter := usecase.NewPlatformAdapterRouter(ingestionUsecase, logger, nil)
	simulatorDefault := !strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production")
	platformEventSimulatorEnabled := config.GetEnvBool("PLATFORM_EVENT_SIMULATOR_ENABLED", simulatorDefault)

	r := chi.NewRouter()
	r.Use(middleware.CurrentWorkspaceMembership(dbPool))
	r.Use(middleware.RequestID)
	r.Use(middleware.TrustedRealIP(strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production")))
	r.Use(middleware.Logger(logger))
	r.Use(middleware.Recovery(logger))
	r.Use(httpserver.BodyLimit(1 << 20))

	httpdelivery.NewIngestionHandler(r, ingestionUsecase, jwtCfg)
	httpdelivery.NewPlatformAdapterHandlerWithOptions(r, platformAdapterRouter, jwtCfg, platformEventSimulatorEnabled)
	commentRelayHandler.RegisterRoutes(r)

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
		if tikTokPublicationReconciler != nil && !tikTokPublicationReconciler.Ready() {
			http.Error(w, "TikTok publication reconciliation not ready", http.StatusServiceUnavailable)
			return
		}
		if tikTokWebhookRecovery != nil && !tikTokWebhookRecovery.Ready() {
			http.Error(w, "TikTok webhook recovery not ready", http.StatusServiceUnavailable)
			return
		}
		if commentDispatcher != nil && !commentDispatcher.Ready() {
			http.Error(w, "comment dispatcher not ready", http.StatusServiceUnavailable)
			return
		}
		if youtubeCollector != nil {
			if err := youtubeCollector.Ready(); err != nil {
				http.Error(w, "YouTube comment collector not ready", http.StatusServiceUnavailable)
				return
			}
		}
		if facebookCollector != nil {
			if err := facebookCollector.Ready(); err != nil {
				http.Error(w, "Facebook comment collector not ready", http.StatusServiceUnavailable)
				return
			}
		}
		if twitchEventSubManager != nil {
			if err := twitchEventSubManager.Ready(); err != nil {
				http.Error(w, "Twitch EventSub manager not ready", http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("READY"))
	})

	webhookHandler.RegisterRoutes(r)
	tiktokHandler.RegisterRoutes(r)
	platformOAuthHandler.RegisterRoutes(r)
	integrationHandler.RegisterRoutes(r)
	commentReadinessHandler.RegisterRoutes(r)
	broadcastDestinationHandler.RegisterPublicRoutes(r)
	facebookLiveLifecycleHandler.RegisterRoutes(r)
	r.Route("/api/v1", func(r chi.Router) {
		webhookHandler.RegisterRoutes(r)
		tiktokHandler.RegisterRoutes(r)
		platformOAuthHandler.RegisterRoutes(r)
		integrationHandler.RegisterRoutes(r)
		commentReadinessHandler.RegisterRoutes(r)
		broadcastDestinationHandler.RegisterPublicRoutes(r)
		facebookLiveLifecycleHandler.RegisterRoutes(r)
		httpdelivery.NewPlatformAdapterHandlerWithOptions(r, platformAdapterRouter, jwtCfg, platformEventSimulatorEnabled)
		commentRelayHandler.RegisterRoutes(r)
	})
	r.Route("/internal/v1", func(r chi.Router) {
		broadcastDestinationHandler.RegisterInternalRoutes(r)
		facebookLiveInternalHandler.RegisterRoutes(r)
	})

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
		logger.Info("platform-connector-service listening", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	var runtimeErr error
	select {
	case <-rootCtx.Done():
		logger.Info("platform-connector-service shutting down")
	case err := <-errCh:
		if err != nil {
			logger.Error("platform-connector-service failed", "error", err)
			runtimeErr = err
		}
	case err := <-workerErrCh:
		logger.Error("platform-connector-service background worker failed", "error", err)
		runtimeErr = err
	}
	stop()

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("server forced to shutdown", "error", err)
		os.Exit(1)
	}
	if commentDispatcherDone != nil {
		select {
		case <-commentDispatcherDone:
		case <-shutdownCtx.Done():
			logger.Error("comment inbox dispatcher shutdown timed out")
		}
	}
	if youtubeCollectorDone != nil {
		select {
		case <-youtubeCollectorDone:
		case <-shutdownCtx.Done():
			logger.Error("YouTube comment collector shutdown timed out")
		}
	}
	if facebookCollectorDone != nil {
		select {
		case <-facebookCollectorDone:
		case <-shutdownCtx.Done():
			logger.Error("Facebook comment collector shutdown timed out")
		}
	}
	if twitchEventSubDone != nil {
		select {
		case <-twitchEventSubDone:
		case <-shutdownCtx.Done():
			logger.Error("Twitch EventSub manager shutdown timed out")
		}
	}

	if tikTokWebhookRecoveryDone != nil {
		select {
		case <-tikTokWebhookRecoveryDone:
		case <-shutdownCtx.Done():
			logger.Error("TikTok webhook recovery shutdown timed out")
		}
	}

	if tikTokPublicationReconcilerDone != nil {
		select {
		case <-tikTokPublicationReconcilerDone:
		case <-shutdownCtx.Done():
			logger.Error("TikTok publication reconciliation shutdown timed out")
		}
	}
	logger.Info("platform-connector-service stopped")
	if runtimeErr != nil {
		os.Exit(1)
	}
}
