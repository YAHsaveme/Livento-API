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

	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/httpserver"
	liventomw "github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)
	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := observability.BootstrapTracing(rootCtx, "audit-service", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	logger.Info("Starting audit-service", "version", version)

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(liventomw.TrustedRealIP(strings.EqualFold(config.GetEnv("APP_ENV", "development"), "production")))
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})

	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("READY"))
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8011"
	}

	addr := fmt.Sprintf(":%s", port)
	if err := httpserver.Run(rootCtx, addr, r, logger, 5*time.Second, 10*time.Second, 10*time.Second, 60*time.Second, 10*time.Second); err != nil {
		logger.Error("server error", "error", err)
		os.Exit(1)
	}
}
