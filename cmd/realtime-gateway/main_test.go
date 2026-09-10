package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	gatewayconfig "github.com/livento/livento/cmd/realtime-gateway/internal/config"
	httpdelivery "github.com/livento/livento/cmd/realtime-gateway/internal/delivery/http"
)

func TestBuildRouterRegistersPublicAndInternalRoutesOnBothPrefixes(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	hub := broker.NewHub(broker.Options{Logger: logger})
	handler := httpdelivery.NewSSEHandler(hub, logger, httpdelivery.SSEHandlerOptions{})
	cfg := gatewayconfig.Config{
		EnableInternalRoutes: true,
		RequireAuth:          false,
	}

	router := buildRouter(cfg, handler, logger)

	for _, path := range []string{
		"/internal/realtime/stats",
		"/api/v1/realtime/internal/realtime/stats",
	} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		responseRecorder := httptest.NewRecorder()
		router.ServeHTTP(responseRecorder, request)

		if responseRecorder.Code != http.StatusOK {
			t.Fatalf("expected %s to return %d, got %d", path, http.StatusOK, responseRecorder.Code)
		}
	}
}
