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

	"github.com/livento/livento/cmd/customer-service/internal/assistant"
	httpdelivery "github.com/livento/livento/cmd/customer-service/internal/delivery/http"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/notification"
	"github.com/livento/livento/cmd/customer-service/internal/payment"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/httpserver"
	"github.com/livento/livento/pkg/mailer"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"
	"github.com/livento/livento/pkg/response"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	paymentConfig, err := loadPaymentCapabilityConfig(os.Getenv)
	if err != nil {
		logger.Error("invalid payment capability configuration", "error", err)
		os.Exit(1)
	}
	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := observability.BootstrapTracing(rootCtx, "customer-service", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	ctx, cancel := context.WithTimeout(rootCtx, 10*time.Second)
	defer cancel()
	db, err := database.NewPostgresPool(ctx, config.LoadDatabaseConfig())
	if err != nil {
		logger.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer database.Close(db)
	redisClient, err := database.NewRedisClient(ctx, config.LoadRedisConfig())
	if err != nil {
		logger.Error("failed to connect to redis", "error_kind", "redis_connect")
		os.Exit(1)
	}
	defer func() {
		if err := redisClient.Close(); err != nil {
			logger.Warn("failed to close redis client", "error_kind", "redis_close")
		}
	}()

	smtpConfig := config.LoadSMTPConfig()
	emailNotifier := notification.NewEmailNotifier(
		mailer.NewSMTPMailer(smtpConfig.Host, smtpConfig.Port, smtpConfig.Username, smtpConfig.Password, smtpConfig.Sender,
			mailer.WithReplyTo(smtpConfig.ReplyTo)),
		config.GetEnv("SUPPORT_NOTIFICATION_EMAIL", ""),
	)
	chatAssistant := assistant.NewOpenAIResponses(assistant.OpenAIResponsesConfig{
		Endpoint: config.GetEnv("SUPPORT_AI_API_URL", "https://api.openai.com/v1/responses"),
		APIKey:   config.GetEnv("SUPPORT_AI_API_KEY", ""),
		Model:    config.GetEnv("SUPPORT_AI_MODEL", ""),
		Timeout:  config.GetEnvDuration("SUPPORT_AI_TIMEOUT", 15*time.Second),
	})
	momoProvider := payment.NewMoMo(payment.MoMoConfig{
		Endpoint:    config.GetEnv("MOMO_ENDPOINT", ""),
		PartnerCode: config.GetEnv("MOMO_PARTNER_CODE", ""), AccessKey: config.GetEnv("MOMO_ACCESS_KEY", ""),
		SecretKey: config.GetEnv("MOMO_SECRET_KEY", ""), PartnerName: config.GetEnv("MOMO_PARTNER_NAME", ""),
		StoreID: config.GetEnv("MOMO_STORE_ID", ""), RequestType: config.GetEnv("MOMO_REQUEST_TYPE", ""),
		Timeout: config.GetEnvDuration("MOMO_TIMEOUT", 10*time.Second),
	})

	// PayOS is always constructed from its credentials: webhooks and reconciliation for links that
	// are already issued keep working. PAYOS_ENABLED only controls NEW checkouts.
	payosProvider := payment.NewPayOS(payment.PayOSConfig{
		Endpoint:    config.GetEnv("PAYOS_ENDPOINT", "https://api-merchant.payos.vn"),
		ClientID:    config.GetEnv("PAYOS_CLIENT_ID", ""),
		APIKey:      config.GetEnv("PAYOS_API_KEY", ""),
		ChecksumKey: config.GetEnv("PAYOS_CHECKSUM_KEY", ""),
		Timeout:     config.GetEnvDuration("PAYOS_TIMEOUT", 10*time.Second),
	})
	usageCredits := payment.NewUsageCreditClient(
		config.GetEnv("USAGE_SERVICE_URL", ""), config.GetEnv("LIVE_CREDIT_INTERNAL_SECRET", ""),
		config.GetEnvDuration("USAGE_SERVICE_TIMEOUT", 5*time.Second),
	)

	repo := repository.NewPostgresRepository(db)
	startInboxExpiryWorker(rootCtx, repo, logger)
	startSessionEmailConsumers(rootCtx, db, repo, logger)
	// Intents exist only for transitions after migration 000086 (no historical backfill); the flag is a kill switch.
	if config.GetEnvBool("TERMINAL_NOTIFICATION_RECONCILER_ENABLED", true) {
		startTerminalNotificationWorker(rootCtx, db, notification.NewOutboxNotifier(repo, config.GetEnvBool(domain.EnvEmailOutboxIncludeAdmins, false)), logger)
	}
	// Every settlement and credit grant records its email intent in the same transaction it commits.
	// Installed unconditionally: EMAIL_OUTBOX_ENABLED stops the sending worker, never the recording,
	// so a message queued while sending is off is delivered once it is switched on.
	repo.WithNotifier(notification.NewOutboxNotifier(repo,
		config.GetEnvBool(domain.EnvEmailOutboxIncludeAdmins, false)))
	repo.WithMediaNotifier(notification.NewOutboxNotifier(repo, config.GetEnvBool(domain.EnvEmailOutboxIncludeAdmins, false)))
	// Internal (team) emails of new/answered media orders: OFF unless the flag is on AND a valid address list is set. A bad
	// list is logged and ignored; it never blocks startup or an order.
	if config.GetEnvBool("MEDIA_ORDERS_TEAM_NOTIFY_ENABLED", false) {
		if emails, perr := notification.ParseTeamEmails(config.GetEnv("MEDIA_ORDERS_TEAM_NOTIFY_EMAILS", "")); perr != nil {
			logger.Error("media orders team notify disabled: invalid MEDIA_ORDERS_TEAM_NOTIFY_EMAILS")
		} else if tn := notification.NewTeamNotifier(repo, emails, config.GetEnv("MEDIA_ORDERS_TEAM_NOTIFY_ADMIN_URL", "")); tn != nil {
			repo.WithMediaTeamNotifier(tn)
		}
	}
	// Internal (team) email of NEW customer feedback: same shape as media orders — OFF unless the flag is on AND a valid
	// address list is set. A bad list is logged and ignored; it never blocks startup or a submission.
	if config.GetEnvBool("FEEDBACK_TEAM_NOTIFY_ENABLED", false) {
		if emails, perr := notification.ParseTeamEmails(config.GetEnv("FEEDBACK_TEAM_NOTIFY_EMAILS", "")); perr != nil {
			logger.Error("feedback team notify disabled: invalid FEEDBACK_TEAM_NOTIFY_EMAILS")
		} else if tn := notification.NewTeamNotifier(repo, emails, config.GetEnv("FEEDBACK_TEAM_NOTIFY_ADMIN_URL", "")); tn != nil {
			repo.WithFeedbackTeamNotifier(tn)
		}
	}
	mediaOrders, err := setupMediaOrders(rootCtx, repo, usageCredits, logger)
	if err != nil {
		logger.Error("invalid media orders configuration", "error", err)
		os.Exit(1)
	}
	startMediaOrderSweeper(rootCtx, mediaOrders, logger)
	startExpiryReminders(rootCtx, repo, usageCredits, usageCredits.Configured(), logger)
	customerUsecase := usecase.NewCustomerUsecase(repo, chatAssistant,
		map[string]domain.PaymentProvider{
			domain.PaymentProviderMoMo:  momoProvider,
			domain.PaymentProviderPayOS: payosProvider,
		}, emailNotifier, usecase.Config{
			PublicWebURL:            strings.TrimRight(config.GetEnv("PUBLIC_WEB_URL", "http://localhost:5173"), "/"),
			PublicAPIURL:            strings.TrimRight(config.GetEnv("PUBLIC_API_URL", config.GetEnv("PUBLIC_BASE_URL", "http://localhost:8080")), "/"),
			CheckoutTTL:             config.GetEnvDuration("PAYMENT_CHECKOUT_TTL", 15*time.Minute),
			CheckoutProviders:       paymentConfig.CheckoutProviders,
			DefaultCheckoutProvider: paymentConfig.DefaultCheckoutProvider,
			ProviderPublicConfig:    paymentConfig.ProviderPublicConfig,
			ApprovedBeneficiaries:   approvedBeneficiaries(os.Getenv("LIVENTO_FINANCE_APPROVED_BENEFICIARY_ACCOUNTS")),
		})
	if usageCredits.Configured() {
		customerUsecase.WithCreditGranter(usageCredits)
	} else {
		logger.Warn("USAGE_SERVICE_URL / LIVE_CREDIT_INTERNAL_SECRET not set: purchased credit stays pending until configured")
	}
	// Retries credit grants, expires unpaid orders and reconciles lost webhooks (all idempotent).
	go customerUsecase.RunWorkers(rootCtx)

	// OC3 finance (ADR-003/005/006). Every switch is off by default; the receipt worker stays idle (receipts remain
	// pending, nothing invented) until a renderer, the issuer identity and the switch are all configured.
	finance := usecase.NewFinance(repo, usecase.FinanceConfig{
		ClaimsEnabled:         config.GetEnvBool("LIVENTO_FINANCE_MANUAL_CLAIMS_ENABLED", false),
		EvidenceEnabled:       config.GetEnvBool("LIVENTO_FINANCE_EVIDENCE_ENABLED", false),
		ApprovedBeneficiaries: approvedBeneficiaries(os.Getenv("LIVENTO_FINANCE_APPROVED_BENEFICIARY_ACCOUNTS")),
		RetentionYears:        config.GetEnvInt("LIVENTO_FINANCE_EVIDENCE_RETENTION_YEARS", 10),
	})
	receipts := usecase.NewReceipts(repo, receiptRenderer(), receiptsConfigFromEnv())
	if ready, reason := receipts.Ready(); ready {
		go receipts.RunWorker(rootCtx)
		logger.Info("receipt issuing is enabled")
	} else {
		logger.Info("receipt issuing is idle", "reason", reason)
	}

	// Sends the queued system email. Off by default: while the flag is off, messages accumulate in the
	// queue and nothing goes out, which is what "temporarily stop sending" has to mean.
	if config.GetEnvBool("EMAIL_OUTBOX_ENABLED", false) {
		emailWorker := usecase.NewEmailOutboxWorker(repo, mailer.NewSMTPMailer(
			smtpConfig.Host, smtpConfig.Port, smtpConfig.Username, smtpConfig.Password, smtpConfig.Sender,
			mailer.WithReplyTo(smtpConfig.ReplyTo)),
			usecase.EmailOutboxConfig{
				Interval:           config.GetEnvDuration("EMAIL_OUTBOX_INTERVAL", 15*time.Second),
				Lease:              config.GetEnvDuration("EMAIL_OUTBOX_LEASE", 2*time.Minute),
				SendTimeout:        config.GetEnvDuration("EMAIL_OUTBOX_SEND_TIMEOUT", 30*time.Second),
				MaxAttempts:        config.GetEnvInt("EMAIL_OUTBOX_MAX_ATTEMPTS", 5),
				MaxPerTick:         config.GetEnvInt("EMAIL_OUTBOX_MAX_PER_TICK", 20),
				RetentionDays:      config.GetEnvInt("EMAIL_OUTBOX_RETENTION_DAYS", 30),
				ReceiptAttachments: receipts.AttachmentFor,
			})
		go emailWorker.Run(rootCtx)
		logger.Info("system email sending is enabled")
	} else {
		logger.Info("system email sending is disabled: queued messages wait for EMAIL_OUTBOX_ENABLED")
	}

	httpConfig := config.LoadHTTPServerConfig()
	internalSecret := strings.TrimSpace(config.GetEnv("CUSTOMER_INTERNAL_SECRET", ""))
	if httpConfig.AppEnv == "production" && len(internalSecret) < 32 {
		logger.Error("CUSTOMER_INTERNAL_SECRET must contain at least 32 characters in production")
		os.Exit(1)
	}
	rateLimitStore := middleware.NewRedisRateLimitStore(redisClient, httpConfig.RateLimitRedisPrefix)
	router := httpserver.NewBaseRouterWithRateLimitStore(httpConfig, logger, rateLimitStore, middleware.CurrentWorkspaceMembership(db))
	router.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		response.JSON(w, r, http.StatusOK, map[string]string{"status": "ok", "service": "customer-service"})
	})
	router.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		checkCtx, checkCancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer checkCancel()
		if err := db.Ping(checkCtx); err != nil {
			response.Error(w, r, http.StatusServiceUnavailable, "NOT_READY", "database unavailable")
			return
		}
		if err := redisClient.Ping(checkCtx).Err(); err != nil {
			response.Error(w, r, http.StatusServiceUnavailable, "NOT_READY", "redis unavailable")
			return
		}
		response.JSON(w, r, http.StatusOK, map[string]string{"status": "ready"})
	})
	var clawbacks domain.OrderClawbacker
	if usageCredits.Configured() {
		clawbacks = usageCredits
	}
	httpdelivery.NewHandler(
		customerUsecase,
		config.LoadJWTConfig(),
		internalSecret,
	).WithOrderAdmin(usecase.NewOrderAdmin(repo, clawbacks)).WithMediaOrders(mediaOrders).WithWalletReader(usageCredits).
		WithFinance(finance, customerUsecase.BusinessProfileSessionCheck()).WithReceipts(receipts).RegisterRoutes(router)

	port := config.GetEnv("PORT", "8012")
	if err := httpserver.Run(rootCtx, fmt.Sprintf(":%s", port), router, logger,
		httpConfig.ReadHeaderTimeout, httpConfig.ReadTimeout, httpConfig.WriteTimeout,
		httpConfig.IdleTimeout, 10*time.Second); err != nil {
		logger.Error("customer-service stopped", "error", err)
		os.Exit(1)
	}
}
