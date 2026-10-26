package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

type runtimeLiveFollowControl interface {
	GetLiveFollow(ctx context.Context, tenantID, streamSessionID string) (json.RawMessage, error)
}

// GetLiveFollow serves the read-only live-follow snapshot to any workspace member (WorkspaceContext already checked
// membership). Upstream detail is never echoed: every failure is a fixed code.
func (h *AIRuntimeHandler) GetLiveFollow(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID, _, ok := runtimeIdentity(w, r)
	if !ok {
		return
	}
	control, supported := h.control.(runtimeLiveFollowControl)
	if !supported {
		response.Error(w, r, http.StatusNotImplemented, "UNSUPPORTED_CAPABILITY", "live follow unavailable")
		return
	}
	snapshot, err := control.GetLiveFollow(r.Context(), tenantID, sessionID)
	if err != nil {
		if errors.Is(err, usecase.ErrLiveFollowSessionMismatch) {
			response.Error(w, r, http.StatusConflict, "LIVE_FOLLOW_SESSION_MISMATCH", "live follow snapshot does not belong to this session")
			return
		}
		response.Error(w, r, http.StatusServiceUnavailable, "LIVE_FOLLOW_UNAVAILABLE", "live follow is temporarily unavailable")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, snapshot)
}
