package httpdelivery

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	"github.com/livento/livento/cmd/realtime-gateway/internal/domain"
	"github.com/livento/livento/pkg/response"
)

type SSEHandlerOptions struct {
	HeartbeatInterval time.Duration
	ReconnectRetry    time.Duration
	InternalSecret    string
	AccessValidator   *AccessValidator
	SubscriberStats   func() any
}

type SSEHandler struct {
	hub     *broker.Hub
	logger  *slog.Logger
	options SSEHandlerOptions
}

func NewSSEHandler(hub *broker.Hub, logger *slog.Logger, opts SSEHandlerOptions) *SSEHandler {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = 25 * time.Second
	}
	if opts.ReconnectRetry <= 0 {
		opts.ReconnectRetry = 5 * time.Second
	}
	opts.InternalSecret = strings.TrimSpace(opts.InternalSecret)
	return &SSEHandler{
		hub:     hub,
		logger:  logger,
		options: opts,
	}
}

func (h *SSEHandler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/workspaces/{tenantID}/events", h.StreamWorkspaceEvents)
	r.Get("/workspaces/{tenantID}/streams/{sessionID}/events", h.StreamSessionEvents)
}

func (h *SSEHandler) RegisterInternalRoutes(r chi.Router) {
	r.Get("/internal/realtime/stats", h.HandleStats)
	r.Post("/internal/realtime/events", h.PublishEvent)
}

func (h *SSEHandler) StreamWorkspaceEvents(w http.ResponseWriter, r *http.Request) {
	h.stream(w, r, chi.URLParam(r, "tenantID"), "")
}

func (h *SSEHandler) StreamSessionEvents(w http.ResponseWriter, r *http.Request) {
	h.stream(w, r, chi.URLParam(r, "tenantID"), chi.URLParam(r, "sessionID"))
}

func (h *SSEHandler) stream(w http.ResponseWriter, r *http.Request, tenantID, sessionID string) {
	if h.options.AccessValidator != nil {
		if err := h.options.AccessValidator.ValidateSSEAccess(r, tenantID); err != nil {
			if accessErr, ok := err.(*AccessError); ok {
				response.Error(w, r, accessErr.Status, accessErr.Code, accessErr.ResponseMessage())
				return
			}
			response.Error(w, r, http.StatusForbidden, "ACCESS_DENIED", "SSE subscription is not allowed")
			return
		}
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		response.Error(w, r, http.StatusInternalServerError, "SSE_UNSUPPORTED", "streaming unsupported")
		return
	}

	filter := domain.SubscriptionFilter{
		TenantID:      strings.TrimSpace(tenantID),
		SessionID:     strings.TrimSpace(sessionID),
		EventTypes:    parseEventTypes(r.URL.Query().Get("event_types")),
		LastEventID:   resolveLastEventID(r),
		Replay:        parseBoolDefault(r.URL.Query().Get("replay"), true),
		IncludeTenant: parseBoolDefault(r.URL.Query().Get("include_tenant_events"), false),
	}
	sub, replay, err := h.hub.Subscribe(filter)
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_SUBSCRIPTION", err.Error())
		return
	}
	defer sub.Close()

	writeSSEHeaders(w)
	writeReplayHeaders(w, replay)
	fmt.Fprintf(w, "retry: %d\n\n", retryMillis(h.options.ReconnectRetry))
	_ = writeSSE(w, "connected", "", map[string]any{
		"tenant_id":          filter.TenantID,
		"session_id":         filter.SessionID,
		"subscriber_id":      sub.ID,
		"last_event_id":      filter.LastEventID,
		"replay_count":       replay.ReplayedEvents,
		"replay_available":   replay.AvailableEvents,
		"replay_gap":         replay.GapDetected,
		"reconnect_retry_ms": retryMillis(h.options.ReconnectRetry),
		"connected_at":       time.Now().UTC(),
	})
	flusher.Flush()

	if replay.GapDetected {
		if err := writeSSE(w, "replay.gap", "", replayGapPayload(filter, replay)); err != nil {
			h.logger.Debug("SSE replay gap write failed", "subscriber_id", sub.ID, "error", err)
			return
		}
		flusher.Flush()
	}

	for _, event := range replay.Events {
		if err := writeRealtimeEvent(w, event); err != nil {
			h.logger.Debug("SSE replay write failed", "subscriber_id", sub.ID, "error", err)
			return
		}
		flusher.Flush()
	}

	ticker := time.NewTicker(h.options.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			h.logger.Debug("SSE client disconnected",
				"subscriber_id", sub.ID,
				"tenant_id", filter.TenantID,
				"session_id", filter.SessionID,
			)
			return
		case <-ticker.C:
			if err := writeSSE(w, "ping", "", map[string]any{"time": time.Now().UTC()}); err != nil {
				return
			}
			flusher.Flush()
		case event, ok := <-sub.C:
			if !ok {
				return
			}
			if err := writeRealtimeEvent(w, event); err != nil {
				h.logger.Debug("SSE event write failed", "subscriber_id", sub.ID, "error", err)
				return
			}
			flusher.Flush()
		}
	}
}

func (h *SSEHandler) PublishEvent(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(r) {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal realtime secret")
		return
	}
	var event domain.Event
	if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid realtime event body")
		return
	}
	result, err := h.hub.Publish(event)
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_EVENT", err.Error())
		return
	}
	response.JSON(w, r, http.StatusAccepted, result)
}

func (h *SSEHandler) HandleStats(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(r) {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal realtime secret")
		return
	}
	hubStats := h.hub.Stats()
	payload := map[string]any{
		"subscribers": hubStats.Subscribers,
		"replay_keys": hubStats.ReplayKeys,
		"published":   hubStats.Published,
		"delivered":   hubStats.Delivered,
		"dropped":     hubStats.Dropped,
		"by_tenant":   hubStats.ByTenant,
		"hub":         hubStats,
	}
	if h.options.SubscriberStats != nil {
		payload["event_subscriber"] = h.options.SubscriberStats()
	}
	response.JSON(w, r, http.StatusOK, payload)
}

func (h *SSEHandler) authorized(r *http.Request) bool {
	if h.options.InternalSecret == "" {
		return true
	}
	got := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
	if got == "" {
		got = strings.TrimSpace(r.Header.Get("X-Realtime-Internal-Secret"))
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(h.options.InternalSecret)) == 1
}

func writeSSEHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
}

func writeReplayHeaders(w http.ResponseWriter, replay broker.ReplayResult) {
	w.Header().Set("X-Livento-Replay-Count", strconv.Itoa(replay.ReplayedEvents))
	if replay.LastEventID != "" {
		w.Header().Set("X-Livento-Last-Event-ID", sanitizeSSEField(replay.LastEventID))
	}
	if replay.GapDetected {
		w.Header().Set("X-Livento-Replay-Gap", "true")
	}
}

func writeRealtimeEvent(w http.ResponseWriter, event domain.Event) error {
	return writeSSE(w, event.EventType, event.EventID, event)
}

func writeSSE(w http.ResponseWriter, eventType, eventID string, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if eventID != "" {
		if _, err := fmt.Fprintf(w, "id: %s\n", sanitizeSSEField(eventID)); err != nil {
			return err
		}
	}
	if eventType != "" {
		if _, err := fmt.Fprintf(w, "event: %s\n", sanitizeSSEField(eventType)); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
		return err
	}
	return nil
}

func parseEventTypes(raw string) map[string]struct{} {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return domain.NewEventTypeSet(strings.Split(raw, ","))
}

func parseBoolDefault(raw string, fallback bool) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback
	}
	return value
}

func resolveLastEventID(r *http.Request) string {
	q := r.URL.Query()
	return firstNonEmpty(
		r.Header.Get("Last-Event-ID"),
		q.Get("last_event_id"),
		q.Get("lastEventId"),
		q.Get("last-event-id"),
	)
}

func retryMillis(value time.Duration) int64 {
	if value <= 0 {
		value = 5 * time.Second
	}
	return value.Milliseconds()
}

func replayGapPayload(filter domain.SubscriptionFilter, replay broker.ReplayResult) map[string]any {
	return map[string]any{
		"tenant_id":          filter.TenantID,
		"session_id":         filter.SessionID,
		"last_event_id":      filter.LastEventID,
		"oldest_event_id":    replay.OldestEventID,
		"newest_event_id":    replay.NewestEventID,
		"available_events":   replay.AvailableEvents,
		"replayed_events":    replay.ReplayedEvents,
		"replay_unavailable": replay.ReplayUnavailable,
		"reconnect_strategy": "resync_snapshot_then_continue",
		"reconnect_required": true,
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func sanitizeSSEField(value string) string {
	value = strings.ReplaceAll(value, "\r", "")
	value = strings.ReplaceAll(value, "\n", "")
	return value
}
