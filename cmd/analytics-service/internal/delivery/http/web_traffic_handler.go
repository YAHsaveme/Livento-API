package httpdelivery

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
)

const (
	webAnalyticsConsentCookie = "livento_analytics_consent"
	webAnalyticsVisitorCookie = "livento_analytics_id"
)

type WebTrafficIngestOptions struct {
	AllowedOrigins   []string
	SecureCookie     bool
	CookieMaxAgeDays int
	MaxBodyBytes     int64
}

type WebTrafficIngestHandler struct {
	service        *usecase.WebTrafficService
	allowedOrigins map[string]struct{}
	secureCookie   bool
	cookieMaxAge   int
	maxBodyBytes   int64
}

func NewWebTrafficIngestHandler(service *usecase.WebTrafficService, options WebTrafficIngestOptions) *WebTrafficIngestHandler {
	origins := make(map[string]struct{}, len(options.AllowedOrigins))
	for _, origin := range options.AllowedOrigins {
		if origin = strings.TrimSuffix(strings.TrimSpace(origin), "/"); origin != "" {
			origins[origin] = struct{}{}
		}
	}
	days := options.CookieMaxAgeDays
	if days <= 0 {
		days = 90
	}
	maxBodyBytes := options.MaxBodyBytes
	if maxBodyBytes <= 0 {
		maxBodyBytes = 32 << 10
	}
	return &WebTrafficIngestHandler{
		service: service, allowedOrigins: origins, secureCookie: options.SecureCookie,
		cookieMaxAge: days * 24 * 60 * 60, maxBodyBytes: maxBodyBytes,
	}
}

func (h *WebTrafficIngestHandler) Collect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Origin")
	if privacyOptOut(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	consent, err := r.Cookie(webAnalyticsConsentCookie)
	if err != nil || consent.Value != "granted" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !h.originAllowed(r) {
		writeError(w, http.StatusForbidden, "ANALYTICS_ORIGIN_FORBIDDEN", "Nguồn gửi dữ liệu phân tích không được phép")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "ANALYTICS_CONTENT_TYPE_REQUIRED", "Dữ liệu phân tích phải dùng application/json")
		return
	}
	var batch domain.WebTrafficBatch
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&batch); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "WEB_TRAFFIC_BODY_TOO_LARGE", "Dữ liệu phân tích vượt giới hạn cho phép")
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_WEB_TRAFFIC", "Dữ liệu phân tích chưa hợp lệ")
		return
	}
	if err := ensureJSONEOF(decoder); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "WEB_TRAFFIC_BODY_TOO_LARGE", "Dữ liệu phân tích vượt giới hạn cho phép")
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_WEB_TRAFFIC", "Dữ liệu phân tích chỉ được chứa một JSON object")
		return
	}
	visitorToken, shouldSetCookie, err := analyticsVisitorToken(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ANALYTICS_ID_FAILED", "Không thể khởi tạo mã phân tích ẩn danh")
		return
	}
	accepted, err := h.service.Collect(r.Context(), visitorToken, batch)
	if err != nil {
		if errors.Is(err, domain.ErrInvalidWebTraffic) {
			writeError(w, http.StatusBadRequest, "INVALID_WEB_TRAFFIC", "Dữ liệu phân tích chưa hợp lệ")
			return
		}
		writeError(w, http.StatusServiceUnavailable, "WEB_TRAFFIC_UNAVAILABLE", "Dịch vụ phân tích tạm thời chưa sẵn sàng")
		return
	}
	if shouldSetCookie {
		h.setCookie(w, webAnalyticsVisitorCookie, visitorToken, h.cookieMaxAge, time.Now().UTC().Add(time.Duration(h.cookieMaxAge)*time.Second))
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"success": true, "data": map[string]int{"accepted": accepted}})
}

type webTrafficConsentRequest struct {
	Status string `json:"status"`
}

func (h *WebTrafficIngestHandler) Consent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Origin")
	if !h.originAllowed(r) {
		writeError(w, http.StatusForbidden, "ANALYTICS_ORIGIN_FORBIDDEN", "Nguồn gửi dữ liệu phân tích không được phép")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "ANALYTICS_CONTENT_TYPE_REQUIRED", "Dữ liệu phân tích phải dùng application/json")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBodyBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var request webTrafficConsentRequest
	if err := decoder.Decode(&request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "WEB_TRAFFIC_BODY_TOO_LARGE", "Dữ liệu phân tích vượt giới hạn cho phép")
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_ANALYTICS_CONSENT", "Lựa chọn đo lường chưa hợp lệ")
		return
	}
	if err := ensureJSONEOF(decoder); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "WEB_TRAFFIC_BODY_TOO_LARGE", "Dữ liệu phân tích vượt giới hạn cho phép")
			return
		}
		writeError(w, http.StatusBadRequest, "INVALID_ANALYTICS_CONSENT", "Lựa chọn đo lường chưa hợp lệ")
		return
	}
	status := strings.ToLower(strings.TrimSpace(request.Status))
	if privacyOptOut(r) {
		status = "denied"
	}
	if status != "granted" && status != "denied" {
		writeError(w, http.StatusBadRequest, "INVALID_ANALYTICS_CONSENT", "Lựa chọn đo lường chưa hợp lệ")
		return
	}
	now := time.Now().UTC()
	h.setCookie(w, webAnalyticsConsentCookie, status, h.cookieMaxAge, now.Add(time.Duration(h.cookieMaxAge)*time.Second))
	if status == "denied" {
		h.setCookie(w, webAnalyticsVisitorCookie, "", -1, time.Unix(1, 0).UTC())
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *WebTrafficIngestHandler) originAllowed(r *http.Request) bool {
	origin := strings.TrimSuffix(strings.TrimSpace(r.Header.Get("Origin")), "/")
	_, allowed := h.allowedOrigins[origin]
	return allowed
}

func (h *WebTrafficIngestHandler) setCookie(w http.ResponseWriter, name, value string, maxAge int, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge, Expires: expires,
		HttpOnly: true, Secure: h.secureCookie, SameSite: http.SameSiteLaxMode,
	})
}

func privacyOptOut(r *http.Request) bool {
	return r.Header.Get("Sec-GPC") == "1" || r.Header.Get("DNT") == "1"
}

func analyticsVisitorToken(r *http.Request) (string, bool, error) {
	if cookie, err := r.Cookie(webAnalyticsVisitorCookie); err == nil && validAnalyticsVisitorToken(cookie.Value) {
		return cookie.Value, false, nil
	}
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", false, err
	}
	return base64.RawURLEncoding.EncodeToString(bytes), true, nil
}

func validAnalyticsVisitorToken(value string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(value))
	return err == nil && len(decoded) == 32
}

func ensureJSONEOF(decoder *json.Decoder) error {
	var extra any
	err := decoder.Decode(&extra)
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("trailing JSON value")
}
