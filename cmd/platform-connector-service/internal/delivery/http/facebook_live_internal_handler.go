package httpdelivery

import (
	"crypto/subtle"
	"errors"
	"github.com/livento/livento/pkg/safeerr"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/response"
)

// FacebookLiveInternalHandler serves stream-service's media join (P0-FB-010).
// Routes are internal-only (bearer secret) and tenant/session scoped. No
// response contains the stream URL or key.
type FacebookLiveInternalHandler struct {
	service *usecase.FacebookLiveLifecycle
	secret  string
}

func NewFacebookLiveInternalHandler(service *usecase.FacebookLiveLifecycle, secret string) *FacebookLiveInternalHandler {
	return &FacebookLiveInternalHandler{service: service, secret: strings.TrimSpace(secret)}
}

func (h *FacebookLiveInternalHandler) RegisterRoutes(r chi.Router) {
	r.Route("/facebook-live/sessions/{tenantID}/{sessionID}", func(r chi.Router) {
		r.Use(h.authorize)
		r.Get("/live-binding", h.Binding)
		r.Get("/live-health", h.Health)
		r.Post("/live-publish", h.Publish)
		r.Post("/live-end", h.End)
	})
}

func (h *FacebookLiveInternalHandler) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.secret == "" {
			response.Error(w, r, http.StatusServiceUnavailable, "INTERNAL_AUTH_NOT_CONFIGURED", "Internal Facebook Live API is not configured")
			return
		}
		provided := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if len(provided) != len(h.secret) || subtle.ConstantTimeCompare([]byte(provided), []byte(h.secret)) != 1 {
			response.Error(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "Invalid internal service credential")
			return
		}
		if h.service == nil {
			response.Error(w, r, http.StatusServiceUnavailable, "FACEBOOK_LIVE_UNAVAILABLE", "Facebook Live lifecycle is not configured")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// internalBinding is the URL-free binding view.
type internalBinding struct {
	BindingID         string `json:"binding_id"`
	State             string `json:"state"`
	DestinationID     string `json:"destination_id"`
	ExternalSessionID string `json:"external_session_id"`
	ProviderStatus    string `json:"provider_status"`
	// UpdatedAt is when the binding last CHANGED (stored; reading it never advances it). The stream-service
	// media monitor uses it as the observation time of a definitive "the Live ended" state.
	UpdatedAt time.Time `json:"updated_at"`
}

// healthView is the allowlisted health answer: a status enum and a health word, nothing else.
func healthView(status, streamHealth string) map[string]string {
	return map[string]string{"provider_status": safeerr.StatusEnum(status), "stream_health": safeerr.HealthEnum(streamHealth)}
}

func viewOf(b *domain.FacebookLiveBinding) internalBinding {
	return internalBinding{BindingID: b.ID, State: b.State, DestinationID: b.DestinationID, ExternalSessionID: b.ExternalSessionID, ProviderStatus: safeerr.StatusEnum(b.ProviderStatus), UpdatedAt: b.UpdatedAt.UTC()}
}

func (h *FacebookLiveInternalHandler) ids(r *http.Request) (string, string) {
	return strings.TrimSpace(chi.URLParam(r, "tenantID")), strings.TrimSpace(chi.URLParam(r, "sessionID"))
}

func (h *FacebookLiveInternalHandler) Binding(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID := h.ids(r)
	binding, err := h.service.Resolve(r.Context(), tenantID, sessionID)
	h.write(w, r, binding, err)
}

func (h *FacebookLiveInternalHandler) Publish(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID := h.ids(r)
	binding, err := h.service.Publish(r.Context(), tenantID, sessionID)
	h.write(w, r, binding, err)
}

func (h *FacebookLiveInternalHandler) End(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID := h.ids(r)
	binding, err := h.service.End(r.Context(), tenantID, sessionID)
	h.write(w, r, binding, err)
}

func (h *FacebookLiveInternalHandler) Health(w http.ResponseWriter, r *http.Request) {
	tenantID, sessionID := h.ids(r)
	health, err := h.service.LiveHealth(r.Context(), tenantID, sessionID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, healthView(health.Status, health.StreamHealth))
}

func (h *FacebookLiveInternalHandler) write(w http.ResponseWriter, r *http.Request, binding *domain.FacebookLiveBinding, err error) {
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	response.JSON(w, r, http.StatusOK, viewOf(binding))
}

func (h *FacebookLiveInternalHandler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrFacebookLiveBindingNotFound):
		response.Error(w, r, http.StatusNotFound, "FACEBOOK_LIVE_BINDING_NOT_FOUND", "Facebook Live binding not found")
	case errors.Is(err, domain.ErrFacebookLiveBindingOwnership):
		response.Error(w, r, http.StatusForbidden, "FACEBOOK_LIVE_BINDING_OWNERSHIP", "Binding does not belong to this page, connection or session")
	case errors.Is(err, domain.ErrFacebookLiveAccessDenied):
		response.Error(w, r, http.StatusForbidden, "FACEBOOK_LIVE_ACCESS_DENIED", "Facebook Live is not allowed for this connection")
	case errors.Is(err, domain.ErrFacebookLiveBindingInProgress), errors.Is(err, domain.ErrFacebookLiveReconciliationRequired),
		errors.Is(err, domain.ErrFacebookLiveDestinationMissing), errors.Is(err, domain.ErrFacebookLiveProviderStateIncompatible):
		response.Error(w, r, http.StatusConflict, "FACEBOOK_LIVE_STATE_INCOMPATIBLE", "Facebook Live state does not allow this action")
	default:
		// The caller only sees a generic 502; the operator needs the Graph code/subcode (never the
		// message or token) to tell a permission problem from an outage.
		slog.Warn("facebook live provider error", "path", r.URL.Path, "error", safeerr.Redact(err.Error(), 300))
		response.Error(w, r, http.StatusBadGateway, "FACEBOOK_LIVE_PROVIDER_ERROR", "Facebook could not complete the request")
	}
}
