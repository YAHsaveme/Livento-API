package httpdelivery

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"github.com/livento/livento/pkg/safeerr"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/facebookapi"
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
	return map[string]string{"provider_status": safeerr.StatusEnum(status), "stream_health": safeerr.HealthEnum(strings.ToLower(strings.TrimSpace(streamHealth)))}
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
	logHealthSample(health.StreamHealthRaw)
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
		logProviderError(err)
		response.Error(w, r, http.StatusBadGateway, "FACEBOOK_LIVE_PROVIDER_ERROR", "Facebook could not complete the request")
	}
}

var providerErrorLog struct {
	sync.Mutex
	key  string
	last time.Time
}

// logProviderError tells the operator why a Facebook Live call returned 502 without leaking
// anything: only the numeric Graph status/code/subcode (or a fixed class) is logged, and the same
// failure is logged at most once a minute because the media join polls every few seconds.
func logProviderError(err error) {
	key := "other"
	var apiErr *facebookapi.APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		key = fmt.Sprintf("graph http=%d code=%d subcode=%d", apiErr.StatusCode, apiErr.Code, apiErr.Subcode)
	} else {
		// Not a Graph reply. Free error text can echo caller-supplied ids or key ids, so only a
		// fixed cause from this list (or the Go error types) is ever logged, never the text itself.
		key = "other: " + knownProviderCause(err)
	}
	providerErrorLog.Lock()
	defer providerErrorLog.Unlock()
	if key == providerErrorLog.key && time.Since(providerErrorLog.last) < time.Minute {
		return
	}
	providerErrorLog.key, providerErrorLog.last = key, time.Now()
	slog.Warn("facebook live provider error", "cause", key)
}

var knownProviderCauses = []string{
	"decode Facebook live health response",
	"decode Facebook live video response",
	"decode Facebook live video list response",
	"facebook live health is not supported by this client",
	"facebook Graph API response exceeded size limit",
	"Facebook live video response did not confirm success",
	"facebook page access token is required",
	"facebook Graph API endpoint is invalid",
	"facebook live video was not found on the expected page",
	"Facebook Graph API unavailable",
	"verify Facebook live before health",
	"facebook live lifecycle dependencies are incomplete",
}

// knownProviderCause returns the first fixed cause the error mentions, else the chain of Go error
// types (type names only), which still separates transport, decode and database failures.
func knownProviderCause(err error) string {
	text := err.Error()
	for _, cause := range knownProviderCauses {
		if strings.Contains(text, cause) {
			return cause
		}
	}
	var types []string
	for e := err; e != nil && len(types) < 4; e = errors.Unwrap(e) {
		types = append(types, fmt.Sprintf("%T", e))
	}
	return strings.Join(types, ">")
}

var healthSampleLog struct {
	sync.Mutex
	raw  string
	last time.Time
}

// logHealthSample shows the operator what Graph really reports as stream_health, once a minute per
// distinct value: its documented type is an object, so the accepted words are not known up front.
func logHealthSample(raw string) {
	if raw == "" {
		return
	}
	healthSampleLog.Lock()
	defer healthSampleLog.Unlock()
	if raw == healthSampleLog.raw && time.Since(healthSampleLog.last) < time.Minute {
		return
	}
	healthSampleLog.raw, healthSampleLog.last = raw, time.Now()
	slog.Info("facebook live stream_health sample", "stream_health", raw)
}
