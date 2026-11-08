package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/payment"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/storage"
)

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// setupMediaOrders builds the manual photo/video order flow. It is OFF unless MEDIA_ORDERS_ENABLED=true; when it is on,
// a missing bucket or credit wallet is a startup error (an opted-in feature must not run half-configured).
func setupMediaOrders(ctx context.Context, repo *repository.PostgresRepository, wallet *payment.UsageCreditClient, logger *slog.Logger) (*usecase.MediaOrders, error) {
	cfg := usecase.MediaOrdersConfig{
		Enabled:       config.GetEnvBool("MEDIA_ORDERS_ENABLED", false),
		Prefix:        strings.Trim(config.GetEnv("MEDIA_ORDERS_S3_PREFIX", "media-orders"), "/"),
		RetentionDays: config.GetEnvInt("MEDIA_ORDERS_RETENTION_DAYS", 30),
	}
	if !cfg.Enabled {
		return usecase.NewMediaOrders(repo, nil, wallet, cfg, logger), nil
	}
	if !wallet.Configured() {
		return nil, fmt.Errorf("MEDIA_ORDERS_ENABLED needs USAGE_SERVICE_URL and LIVE_CREDIT_INTERNAL_SECRET")
	}
	bucket := firstEnv("MEDIA_ORDERS_S3_BUCKET", "S3_BUCKET", "MINIO_BUCKET")
	if bucket == "" {
		return nil, fmt.Errorf("MEDIA_ORDERS_ENABLED needs MEDIA_ORDERS_S3_BUCKET or S3_BUCKET")
	}
	endpoint := firstEnv("S3_ENDPOINT", "MINIO_ENDPOINT")
	if endpoint != "" && !strings.Contains(endpoint, "://") {
		endpoint = "http://" + endpoint
	}
	public := firstEnv("S3_PUBLIC_ENDPOINT", "MINIO_PUBLIC_ENDPOINT")
	if public != "" && !strings.Contains(public, "://") {
		public = "http://" + public
	}
	region := firstEnv("S3_REGION", "AWS_REGION")
	if region == "" {
		region = "us-east-1"
	}
	client, err := storage.NewS3Client(ctx, storage.Config{Endpoint: endpoint, PublicEndpoint: public, Region: region,
		AccessKeyID: firstEnv("S3_ACCESS_KEY", "MINIO_ROOT_USER"), SecretAccessKey: firstEnv("S3_SECRET_KEY", "MINIO_ROOT_PASSWORD"), Bucket: bucket})
	if err != nil {
		return nil, fmt.Errorf("media orders storage: %w", err)
	}
	logger.Info("media orders enabled", "bucket", bucket, "prefix", cfg.Prefix, "retention_days", cfg.RetentionDays)
	return usecase.NewMediaOrders(repo, client, wallet, cfg, logger), nil
}

// startMediaOrderSweeper runs retention (30 days after delivery), orphan-upload cleanup and pending refunds on a timer.
// Same shape as the other sweepers: one goroutine, a bounded context per pass, errors logged and retried next tick.
func startMediaOrderSweeper(ctx context.Context, media *usecase.MediaOrders, logger *slog.Logger) {
	if !media.Enabled() {
		return
	}
	interval := config.GetEnvDuration("MEDIA_ORDERS_SWEEP_INTERVAL", time.Hour)
	go func() {
		for {
			pass, cancel := context.WithTimeout(ctx, 2*time.Minute)
			refunds, files, err := media.Sweep(pass)
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.Error("media order sweep failed", "error", err)
			} else if refunds+files > 0 {
				logger.Info("media order sweep", "refunds_finished", refunds, "files_deleted", files)
			}
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}
