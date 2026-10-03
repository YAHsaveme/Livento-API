package http

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/response"
)

const terminalCallbackMaxBytes = 64 << 10

// AIRuntimeTerminalHandler is the internal C-TERMINAL-001 receiver and reader.
// It is DISABLED by default: until enabled with a secret every call, including
// an authenticated one, is rejected 503 before anything is read or written.
type AIRuntimeTerminalHandler struct {
	repo    domain.TerminalOutcomeRepository
	enabled bool
	secret  string
}

func NewAIRuntimeTerminalHandler(repo domain.TerminalOutcomeRepository, enabled bool, secret string) *AIRuntimeTerminalHandler {
	return &AIRuntimeTerminalHandler{repo: repo, enabled: enabled, secret: strings.TrimSpace(secret)}
}

func (h *AIRuntimeTerminalHandler) RegisterRoutes(r chi.Router) {
	r.Use(h.gate)
	r.Post("/records", h.Record)
	r.Get("/tenants/{tenantID}/sessions/{sessionID}", h.Latest)
	r.Get("/tenants/{tenantID}/sessions/{sessionID}/generations/{generation}", h.ByGeneration)
}

// gate fails closed: disabled, unconfigured or unauthenticated calls never
// reach the repository.
func (h *AIRuntimeTerminalHandler) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !h.enabled || h.secret == "" || h.repo == nil {
			response.Error(w, r, http.StatusServiceUnavailable, "TERMINAL_OUTCOMES_DISABLED", "durable terminal outcomes are not enabled")
			return
		}
		provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
		if subtle.ConstantTimeCompare([]byte(provided), []byte(h.secret)) != 1 {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid internal credentials")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (h *AIRuntimeTerminalHandler) Record(w http.ResponseWriter, r *http.Request) {
	var record executioncontract.TerminalRecord
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, terminalCallbackMaxBytes))
	if err := dec.Decode(&record); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.Error(w, r, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "terminal record is too large")
			return
		}
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "terminal record is not valid JSON")
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		response.Error(w, r, http.StatusBadRequest, "INVALID_JSON", "unexpected data after the terminal record")
		return
	}
	// api_supervisor records carry lease-closing authority downstream (usage-service denies leases and
	// bounds billing on them): only the supervisor's own writer (the repository, in process) may create
	// one. This Runtime-facing route, reachable with the callback secret, must never accept the source.
	if record.Source == executioncontract.SourceAPISupervisor {
		response.Error(w, r, http.StatusForbidden, "SOURCE_NOT_ALLOWED", "this route does not accept supervisor records")
		return
	}
	result, err := h.repo.RecordTerminal(r.Context(), record)
	var rejection *domain.TerminalRejection
	switch {
	case err == nil:
		status := http.StatusOK
		if result.Status == "created" {
			status = http.StatusCreated
		}
		response.JSON(w, r, status, result)
	case errors.As(err, &rejection):
		response.JSON(w, r, http.StatusConflict, map[string]any{
			"code": string(rejection.Reason), "audit": string(rejection.Audit), "record": rejection.Existing,
		})
	case errors.Is(err, domain.ErrTerminalStaleGeneration):
		response.JSON(w, r, http.StatusConflict, map[string]any{"code": string(executioncontract.ReasonStaleGeneration)})
	case errors.Is(err, domain.ErrTerminalBindingMismatch):
		response.JSON(w, r, http.StatusConflict, map[string]any{"code": "binding_mismatch"})
	case errors.Is(err, domain.ErrTerminalUnknownSession):
		response.Error(w, r, http.StatusNotFound, "UNKNOWN_SESSION", "no runtime mapping for the business session")
	case errors.Is(err, executioncontract.ErrInvalidTerminalRecord):
		response.Error(w, r, http.StatusUnprocessableEntity, "INVALID_TERMINAL_RECORD", err.Error())
	default:
		response.Error(w, r, http.StatusServiceUnavailable, "TERMINAL_STORE_UNAVAILABLE", "terminal record was not stored; retry")
	}
}

func (h *AIRuntimeTerminalHandler) Latest(w http.ResponseWriter, r *http.Request) {
	h.read(w, r, nil)
}

func (h *AIRuntimeTerminalHandler) ByGeneration(w http.ResponseWriter, r *http.Request) {
	generation := chi.URLParam(r, "generation")
	if generation == "" || len(generation) > 255 {
		response.Error(w, r, http.StatusBadRequest, "INVALID_GENERATION", "generation is required and at most 255 bytes")
		return
	}
	h.read(w, r, &generation)
}

func (h *AIRuntimeTerminalHandler) read(w http.ResponseWriter, r *http.Request, generation *string) {
	tenantID, sessionID := chi.URLParam(r, "tenantID"), chi.URLParam(r, "sessionID")
	if _, err := uuid.Parse(tenantID); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_TENANT", "tenant id must be a UUID")
		return
	}
	if _, err := uuid.Parse(sessionID); err != nil {
		response.Error(w, r, http.StatusBadRequest, "INVALID_SESSION", "session id must be a UUID")
		return
	}
	var (
		stored *domain.StoredTerminal
		err    error
	)
	if generation != nil {
		stored, err = h.repo.GetTerminal(r.Context(), tenantID, sessionID, *generation)
	} else {
		stored, err = h.repo.LatestTerminal(r.Context(), tenantID, sessionID)
	}
	switch {
	case err == nil:
		response.JSON(w, r, http.StatusOK, stored)
	case errors.Is(err, domain.ErrTerminalNotFound):
		response.Error(w, r, http.StatusNotFound, "TERMINAL_NOT_FOUND", "no durable terminal outcome is recorded")
	default:
		response.Error(w, r, http.StatusServiceUnavailable, "TERMINAL_STORE_UNAVAILABLE", "terminal outcome could not be read")
	}
}
