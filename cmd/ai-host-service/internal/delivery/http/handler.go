package http

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
)

type aiHostHandler struct {
	usecase domain.AIHostUsecase
}

func NewAIHostHandler(r chi.Router, usecase domain.AIHostUsecase) {
	handler := &aiHostHandler{usecase: usecase}

	// Assuming the router passed here is already mounted at /api/v1/workspaces/{tenantID}/ai-hosts
	// AND middleware has extracted TenantID and UserID into the context.
	r.With(middleware.RequireRole("owner", "admin")).Post("/", handler.CreateAIHost)
	r.Get("/", handler.GetAIHosts)
	r.Get("/{hostID}", handler.GetAIHost)
	r.With(middleware.RequireRole("owner", "admin")).Put("/{hostID}", handler.UpdateAIHost)
	r.With(middleware.RequireRole("owner")).Delete("/{hostID}", handler.DeleteAIHost)

	r.With(middleware.RequireRole("owner", "admin")).Post("/{hostID}/configs", handler.CreateConfig)
	r.Get("/{hostID}/configs", handler.GetConfigs)
	r.Get("/{hostID}/active-config", handler.GetActiveConfig)

	// E.g., PUT /configs/{configID}/status with body {"status": "approved"}
	r.With(middleware.RequireRole("owner", "admin")).Put("/{hostID}/configs/{configID}/status", handler.UpdateConfigStatus)
}

// Helpers for request extraction
func getTenantID(r *http.Request) string {
	return chi.URLParam(r, "tenantID")
}

func getUserID(r *http.Request) string {
	return middleware.GetUserID(r.Context())
}

func respondJSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(payload)
}

func respondError(w http.ResponseWriter, status int, message string) {
	respondJSON(w, status, map[string]string{"error": message})
}

// Handlers

func (h *aiHostHandler) CreateAIHost(w http.ResponseWriter, r *http.Request) {
	tenantID := getTenantID(r)
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request payload")
		return
	}

	host, err := h.usecase.CreateAIHost(r.Context(), tenantID, req.Name, req.Description)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	respondJSON(w, http.StatusCreated, host)
}

func (h *aiHostHandler) GetAIHosts(w http.ResponseWriter, r *http.Request) {
	tenantID := getTenantID(r)
	hosts, err := h.usecase.GetAIHosts(r.Context(), tenantID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, hosts)
}

func (h *aiHostHandler) GetAIHost(w http.ResponseWriter, r *http.Request) {
	tenantID := getTenantID(r)
	hostID := chi.URLParam(r, "hostID")

	host, err := h.usecase.GetAIHost(r.Context(), tenantID, hostID)
	if err != nil {
		respondError(w, http.StatusNotFound, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, host)
}

func (h *aiHostHandler) UpdateAIHost(w http.ResponseWriter, r *http.Request) {
	tenantID := getTenantID(r)
	hostID := chi.URLParam(r, "hostID")
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request payload")
		return
	}

	host, err := h.usecase.UpdateAIHost(r.Context(), tenantID, hostID, req.Name, req.Description)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, host)
}

func (h *aiHostHandler) DeleteAIHost(w http.ResponseWriter, r *http.Request) {
	tenantID := getTenantID(r)
	hostID := chi.URLParam(r, "hostID")

	if err := h.usecase.DeleteAIHost(r.Context(), tenantID, hostID); err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"message": "ai host deleted"})
}

func (h *aiHostHandler) CreateConfig(w http.ResponseWriter, r *http.Request) {
	tenantID := getTenantID(r)
	hostID := chi.URLParam(r, "hostID")
	userID := getUserID(r)
	if userID == "" {
		respondError(w, http.StatusUnauthorized, "missing authenticated user")
		return
	}

	var req struct {
		MediaProfile domain.MediaProfile `json:"media_profile"`
		PromptConfig domain.PromptConfig `json:"prompt_config"`
		// Absent keeps the host's current avatar; "" clears it; a value pins that catalog avatar.
		AvatarCatalogID *string `json:"avatar_catalog_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request payload")
		return
	}

	config, err := h.usecase.CreateConfigVersion(r.Context(), tenantID, hostID, userID, req.MediaProfile, req.PromptConfig, req.AvatarCatalogID)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error()) // Often validation error
		return
	}

	respondJSON(w, http.StatusCreated, config)
}

func (h *aiHostHandler) GetConfigs(w http.ResponseWriter, r *http.Request) {
	tenantID := getTenantID(r)
	hostID := chi.URLParam(r, "hostID")

	configs, err := h.usecase.GetConfigs(r.Context(), tenantID, hostID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, configs)
}

func (h *aiHostHandler) GetActiveConfig(w http.ResponseWriter, r *http.Request) {
	tenantID := getTenantID(r)
	hostID := chi.URLParam(r, "hostID")

	config, err := h.usecase.GetActiveConfig(r.Context(), tenantID, hostID)
	if err != nil {
		respondError(w, http.StatusNotFound, "active config not found")
		return
	}
	respondJSON(w, http.StatusOK, config)
}

func (h *aiHostHandler) UpdateConfigStatus(w http.ResponseWriter, r *http.Request) {
	tenantID := getTenantID(r)
	hostID := chi.URLParam(r, "hostID")
	configID := chi.URLParam(r, "configID")
	// Note: You would extract role from context to verify if user is owner/admin here before proceeding.

	var req struct {
		Status string `json:"status"` // expected: 'approved' or 'active'
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request payload")
		return
	}

	var err error
	switch req.Status {
	case domain.ConfigStatusApproved:
		err = h.usecase.ApproveConfig(r.Context(), tenantID, hostID, configID)
	case domain.ConfigStatusActive:
		err = h.usecase.ActivateConfig(r.Context(), tenantID, hostID, configID)
	default:
		respondError(w, http.StatusBadRequest, "invalid status transition")
		return
	}

	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	respondJSON(w, http.StatusOK, map[string]string{"message": "status updated successfully"})
}
