package httpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const defaultHTTPSpanName = "http.server"

// InstrumentHandler adds W3C trace extraction and HTTP server spans. Keeping
// this at the final handler boundary avoids duplicate spans across router types.
func InstrumentHandler(handler http.Handler) http.Handler {
	return otelhttp.NewHandler(handler, defaultHTTPSpanName)
}

// Run starts the HTTP server and handles graceful shutdown.
func Run(ctx context.Context, addr string, handler http.Handler, logger *slog.Logger, readHeaderTimeout, readTimeout, writeTimeout, idleTimeout, shutdownTimeout time.Duration) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           InstrumentHandler(handler),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    1 << 20, // 1 MB
	}

	errCh := make(chan error, 1)

	go func() {
		logger.Info("http server started", "addr", addr)

		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}

		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		logger.Info("http server shutting down")

		return srv.Shutdown(shutdownCtx)

	case err := <-errCh:
		return err
	}
}
