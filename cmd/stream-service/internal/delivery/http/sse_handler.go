package httpdelivery

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

const streamSSERetryInterval = 5 * time.Second

// SSEHandler exposes the Server-Sent Events endpoint to clients.
type SSEHandler struct {
	broker *SSEBroker
	jwtCfg config.JWTConfig
	logger *slog.Logger
}

func NewSSEHandler(broker *SSEBroker, jwtCfg config.JWTConfig, logger *slog.Logger) *SSEHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &SSEHandler{
		broker: broker,
		jwtCfg: jwtCfg,
		logger: logger,
	}
}

func (h *SSEHandler) RegisterRoutes(r chi.Router) {
	// e.g. mounted at /api/v1/workspaces/{tenantID}/streams/{sessionID}/events
	r.Use(middleware.Auth(h.jwtCfg))
	r.Get("/", h.StreamEvents)
}

func (h *SSEHandler) StreamEvents(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantID")
	sessionID := chi.URLParam(r, "sessionID")
	userID := middleware.GetUserID(r.Context())
	if userID == "" {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Missing authenticated user")
		return
	}
	if tenantID == "" || sessionID == "" {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "tenantID and sessionID are required")
		return
	}
	if _, ok, err := middleware.CurrentWorkspaceRole(r, tenantID); err != nil {
		response.Error(w, r, http.StatusServiceUnavailable, "WORKSPACE_CHECK_FAILED", "Chưa thể kiểm tra quyền workspace. Vui lòng thử lại.")
		return
	} else if !ok {
		response.Error(w, r, http.StatusForbidden, "TENANT_FORBIDDEN", "token is not allowed to access this tenant")
		return
	}

	// Verify the connection supports SSE
	flusher, ok := w.(http.Flusher)
	if !ok {
		response.Error(w, r, http.StatusInternalServerError, "SSE_UNSUPPORTED", "streaming unsupported")
		return
	}

	// Set required headers for SSE
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	// CORS headers should be handled by middleware, but good to ensure if needed

	// Subscribe to broker
	lastEventID := resolveStreamLastEventID(r)
	ch, replay := h.broker.Subscribe(tenantID, sessionID, lastEventID)
	w.Header().Set("X-Livento-Replay-Count", strconv.Itoa(replay.ReplayedEvents))
	if lastEventID != "" {
		w.Header().Set("X-Livento-Last-Event-ID", sanitizeStreamSSEField(lastEventID))
	}
	if replay.GapDetected {
		w.Header().Set("X-Livento-Replay-Gap", "true")
	}

	// Ensure we unsubscribe when the client disconnects
	defer h.broker.Unsubscribe(tenantID, sessionID, ch)

	// Send an initial connected event
	fmt.Fprintf(w, "retry: %d\n\n", streamSSERetryInterval.Milliseconds())
	_ = writeStreamSSE(w, SSEEvent{
		Type:      "connected",
		CreatedAt: time.Now().UTC(),
		Data: map[string]any{
			"tenant_id":          tenantID,
			"session_id":         sessionID,
			"last_event_id":      lastEventID,
			"replay_count":       replay.ReplayedEvents,
			"replay_available":   replay.AvailableEvents,
			"replay_gap":         replay.GapDetected,
			"reconnect_retry_ms": streamSSERetryInterval.Milliseconds(),
			"connected_at":       time.Now().UTC(),
		},
	})
	flusher.Flush()

	if replay.GapDetected {
		_ = writeStreamSSE(w, SSEEvent{
			Type:      "replay.gap",
			CreatedAt: time.Now().UTC(),
			Data: map[string]any{
				"tenant_id":          tenantID,
				"session_id":         sessionID,
				"last_event_id":      lastEventID,
				"oldest_event_id":    replay.OldestEventID,
				"newest_event_id":    replay.NewestEventID,
				"available_events":   replay.AvailableEvents,
				"replayed_events":    replay.ReplayedEvents,
				"reconnect_required": true,
				"reconnect_strategy": "resync_snapshot_then_continue",
			},
		})
		flusher.Flush()
	}

	for _, event := range replay.Events {
		if err := writeStreamSSE(w, event); err != nil {
			h.logger.Debug("SSE replay write failed", "tenant_id", tenantID, "session_id", sessionID, "error", err)
			return
		}
		flusher.Flush()
	}

	// Keep connection alive with periodic pings
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	// Listen for events or client disconnect
	for {
		select {
		case <-r.Context().Done():
			// Client closed the connection
			h.logger.Debug("SSE client disconnected", "tenant_id", tenantID, "session_id", sessionID)
			return

		case <-ticker.C:
			// Send ping to keep connection alive through proxies
			_ = writeStreamSSE(w, SSEEvent{
				Type:      "ping",
				CreatedAt: time.Now().UTC(),
				Data:      map[string]any{"time": time.Now().UTC()},
			})
			flusher.Flush()

		case event, ok := <-ch:
			if !ok {
				// Channel closed by broker
				return
			}
			// Write the event format required by SSE standard
			if err := writeStreamSSE(w, event); err != nil {
				h.logger.Debug("SSE write failed", "tenant_id", tenantID, "session_id", sessionID, "error", err)
				return
			}
			flusher.Flush()
		}
	}
}

func writeStreamSSE(w http.ResponseWriter, event SSEEvent) error {
	if event.ID != "" {
		if _, err := fmt.Fprintf(w, "id: %s\n", sanitizeStreamSSEField(event.ID)); err != nil {
			return err
		}
	}
	if event.Type != "" {
		if _, err := fmt.Fprintf(w, "event: %s\n", sanitizeStreamSSEField(event.Type)); err != nil {
			return err
		}
	}
	payload, err := marshalSSEData(event)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
	return err
}

func resolveStreamLastEventID(r *http.Request) string {
	q := r.URL.Query()
	return firstNonEmptyStreamSSE(
		r.Header.Get("Last-Event-ID"),
		q.Get("last_event_id"),
		q.Get("lastEventId"),
		q.Get("last-event-id"),
	)
}

func firstNonEmptyStreamSSE(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func sanitizeStreamSSEField(value string) string {
	value = strings.ReplaceAll(value, "\r", "")
	value = strings.ReplaceAll(value, "\n", "")
	return value
}
