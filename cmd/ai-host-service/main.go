package main

import (
	"context"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	deliveryHttp "github.com/livento/livento/cmd/ai-host-service/internal/delivery/http"
	"github.com/livento/livento/cmd/ai-host-service/internal/repository"
	"github.com/livento/livento/cmd/ai-host-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/httpserver"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)
	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := observability.BootstrapTracing(rootCtx, "ai-host-service", version)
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
	dbPool, err := database.NewPostgresPool(dbCtx, config.LoadDatabaseConfig())
	cancelDB()
	if err != nil {
		log.Fatalf("Unable to connect to database: %v\n", err)
	}
	defer database.Close(dbPool)

	// Dependency Injection
	repo := repository.NewPostgresAIHostRepository(dbPool)
	aiHostUsecase := usecase.NewAIHostUsecase(repo)
	productUsecase := usecase.NewProductUsecase(repository.NewPostgresProductRepository(dbPool))

	// Router
	r := chi.NewRouter()

	jwtCfg := config.LoadJWTConfig()

	// Middlewares
	r.Use(middleware.CurrentWorkspaceMembership(dbPool))
	r.Use(middleware.RequestID)
	r.Use(middleware.Logger(logger))
	r.Use(middleware.Recovery(logger))
	r.Use(httpserver.BodyLimit(1 << 20))

	// Health check
	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.Write([]byte("ok"))
	})

	r.Group(func(r chi.Router) {
		r.Use(middleware.Auth(jwtCfg))
		r.Route("/api/v1/workspaces/{tenantID}/ai-hosts", func(r chi.Router) {
			r.Use(middleware.WorkspaceContext)
			deliveryHttp.NewAIHostHandler(r, aiHostUsecase)
		})
		r.Route("/api/v1/workspaces/{tenantID}/products", func(r chi.Router) {
			r.Use(middleware.WorkspaceContext)
			deliveryHttp.NewProductHandler(r, productUsecase)
		})
	})

	// Server
	port := os.Getenv("PORT")
	if port == "" {
		port = "8003"
	}
	server := &http.Server{
		Addr:              ":" + port,
		Handler:           httpserver.InstrumentHandler(r),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("Starting AI Host Service on port %s", port)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-rootCtx.Done():
	case err := <-errCh:
		if err != nil {
			logger.Error("ai-host-service failed", "error", err)
			return
		}
	}
	log.Println("Shutting down server...")

	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Fatalf("Server forced to shutdown: %v", err)
	}
}
