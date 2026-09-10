package httpdelivery

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/playback"
	"github.com/livento/livento/pkg/response"
)

// TimelineHandler handles HTTP requests for playback timelines.
type TimelineHandler struct {
	manager domain.TimelineManager
	logger  *slog.Logger
}

// NewTimelineHandler creates a new TimelineHandler.
func NewTimelineHandler(manager domain.TimelineManager, logger *slog.Logger) *TimelineHandler {
	return &TimelineHandler{
		manager: manager,
		logger:  logger,
	}
}

// RegisterRoutes registers the timeline routes.
func (h *TimelineHandler) RegisterRoutes(r chi.Router) {
	// e.g. GET /api/v1/workspaces/{tenantID}/streams/{sessionID}/timeline
	r.Get("/timeline", h.GetTimeline)
	r.Get("/timeline/snapshot", h.GetTimelineSnapshot)
}

// GetTimeline fetches the playback timeline script for the stream.
func (h *TimelineHandler) GetTimeline(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantID")
	sessionID := chi.URLParam(r, "sessionID")

	if tenantID == "" || sessionID == "" {
		response.Error(w, r, http.StatusBadRequest, "MISSING_PARAMS", "tenantID and sessionID are required")
		return
	}

	timeline, err := h.manager.GetTimeline(r.Context(), tenantID, sessionID)
	if err != nil {
		h.logger.Error("failed to get playback timeline", "error", err, "session_id", sessionID)
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to build timeline")
		return
	}

	response.JSON(w, r, http.StatusOK, timeline)
}

// GetTimelineSnapshot resolves active timeline segments for a given playback time.
func (h *TimelineHandler) GetTimelineSnapshot(w http.ResponseWriter, r *http.Request) {
	tenantID := chi.URLParam(r, "tenantID")
	sessionID := chi.URLParam(r, "sessionID")

	if tenantID == "" || sessionID == "" {
		response.Error(w, r, http.StatusBadRequest, "MISSING_PARAMS", "tenantID and sessionID are required")
		return
	}

	timeline, err := h.manager.GetTimeline(r.Context(), tenantID, sessionID)
	if err != nil {
		h.logger.Error("failed to get playback timeline snapshot", "error", err, "session_id", sessionID)
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to build timeline snapshot")
		return
	}

	elapsedMS, hasElapsed, err := optionalNonNegativeIntQuery(r, "elapsed_ms")
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_ELAPSED_MS", "elapsed_ms must be a non-negative integer")
		return
	}
	if hasElapsed {
		response.JSON(w, r, http.StatusOK, playback.SnapshotAtElapsed(timeline, elapsedMS))
		return
	}

	atMS, hasAtMS, err := optionalNonNegativeInt64Query(r, "at_ms")
	if err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_AT_MS", "at_ms must be a non-negative Unix timestamp in milliseconds")
		return
	}
	if hasAtMS {
		response.JSON(w, r, http.StatusOK, playback.SnapshotAt(timeline, time.UnixMilli(atMS).UTC()))
		return
	}

	response.JSON(w, r, http.StatusOK, playback.SnapshotAt(timeline, time.Now().UTC()))
}

func optionalNonNegativeIntQuery(r *http.Request, key string) (int, bool, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return 0, false, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, true, err
	}
	if value < 0 {
		return 0, true, strconv.ErrSyntax
	}
	return value, true, nil
}

func optionalNonNegativeInt64Query(r *http.Request, key string) (int64, bool, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return 0, false, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, true, err
	}
	if value < 0 {
		return 0, true, strconv.ErrSyntax
	}
	return value, true, nil
}
