package httpdelivery

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

// SessionLister reads sessions that have not reached a terminal state, across workspaces.
type SessionLister interface {
	ListOpenSessions(ctx context.Context, limit int) ([]OpenSession, error)
}

type OpenSession struct {
	ID        string    `json:"id"`
	TenantID  string    `json:"tenant_id"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type poolSessionLister struct{ pool *pgxpool.Pool }

func NewPoolSessionLister(pool *pgxpool.Pool) SessionLister { return poolSessionLister{pool: pool} }

func (l poolSessionLister) ListOpenSessions(ctx context.Context, limit int) ([]OpenSession, error) {
	rows, err := l.pool.Query(ctx, `
		SELECT id::text, tenant_id::text, title, status, created_at, updated_at
		FROM stream_sessions
		WHERE status IN ('preparing','ready','live','paused','ending')
		ORDER BY updated_at ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenSession
	for rows.Next() {
		var s OpenSession
		if err := rows.Scan(&s.ID, &s.TenantID, &s.Title, &s.Status, &s.CreatedAt, &s.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// InternalAdminSessionsHandler lets the platform admin see and force-end sessions that are stuck.
// Same internal secret as the other /internal/ai routes; only reachable from the private network.
type InternalAdminSessionsHandler struct {
	streams domain.StreamUsecase
	lister  SessionLister
	secret  string
	logger  *slog.Logger
}

func NewInternalAdminSessionsHandler(streams domain.StreamUsecase, lister SessionLister, secret string, logger *slog.Logger) *InternalAdminSessionsHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &InternalAdminSessionsHandler{streams: streams, lister: lister, secret: strings.TrimSpace(secret), logger: logger}
}

func (h *InternalAdminSessionsHandler) RegisterRoutes(r chi.Router) {
	r.Get("/admin/open-sessions", h.List)
	r.Post("/admin/sessions/{tenantID}/{sessionID}/force-end", h.ForceEnd)
}

var adminUUIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (h *InternalAdminSessionsHandler) authorized(w http.ResponseWriter, r *http.Request) bool {
	provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
	if h.secret == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(h.secret)) != 1 {
		response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal credentials")
		return false
	}
	return true
}

func (h *InternalAdminSessionsHandler) List(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(w, r) {
		return
	}
	sessions, err := h.lister.ListOpenSessions(r.Context(), 100)
	if err != nil {
		h.logger.Error("admin open-session listing failed", "error", err)
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "listing failed")
		return
	}
	if sessions == nil {
		sessions = []OpenSession{}
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"sessions": sessions})
}

type adminForceEndRequest struct {
	Reason string `json:"reason"`
}

func (h *InternalAdminSessionsHandler) ForceEnd(w http.ResponseWriter, r *http.Request) {
	if !h.authorized(w, r) {
		return
	}
	tenantID, sessionID := chi.URLParam(r, "tenantID"), chi.URLParam(r, "sessionID")
	if !adminUUIDRE.MatchString(tenantID) || !adminUUIDRE.MatchString(sessionID) {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "tenant and session ids must be UUIDs")
		return
	}
	var req adminForceEndRequest
	if err := decodeJSON(r, &req); err != nil {
		response.Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "Invalid request body")
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" || len(reason) > 200 {
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "reason is required (max 200 characters)")
		return
	}
	// The existing emergency stop owns the whole teardown (runtime, egress, credit settlement) and is idempotent.
	session, err := h.streams.EmergencyStop(r.Context(), tenantID, sessionID, "platform-admin", domain.EmergencyStopSessionRequest{
		Reason: reason,
		Source: "platform_admin",
	})
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrSessionNotFound):
			response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "session not found")
		case errors.Is(err, usecase.ErrEmergencyStopUseCommand):
			// A live stream whose execution is still alive is not stuck; only its merchant's audited end command may stop it.
			response.Error(w, r, http.StatusConflict, "SESSION_STILL_RUNNING", "session is still running")
		case errors.Is(err, domain.ErrTerminalSession), errors.Is(err, domain.ErrInvalidStatusTransition):
			response.Error(w, r, http.StatusConflict, "INVALID_TRANSITION", "session already finished")
		case errors.Is(err, domain.ErrValidation):
			response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "invalid request")
		default:
			h.logger.Error("admin force-end failed", "error", err)
			response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "force end failed")
		}
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"id": session.ID, "status": session.Status})
}
