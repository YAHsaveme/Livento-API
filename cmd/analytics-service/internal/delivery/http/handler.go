package httpdelivery

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/analytics-service/internal/domain"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
)

type Handler struct {
	service      *usecase.QueryService
	metrics      *usecase.MetricsService
	webTraffic   *usecase.WebTrafficService
	productUsage *usecase.ProductUsageService
	maxRangeDays int
	now          func() time.Time
}

type HandlerOption func(*Handler)

func WithMetricsService(service *usecase.MetricsService) HandlerOption {
	return func(handler *Handler) { handler.metrics = service }
}

func WithWebTrafficService(service *usecase.WebTrafficService) HandlerOption {
	return func(handler *Handler) { handler.webTraffic = service }
}

func NewHandler(service *usecase.QueryService, maxRangeDays int, options ...HandlerOption) *Handler {
	if maxRangeDays <= 0 {
		maxRangeDays = 366
	}
	handler := &Handler{service: service, maxRangeDays: maxRangeDays, now: func() time.Time { return time.Now().UTC() }}
	for _, option := range options {
		if option != nil {
			option(handler)
		}
	}
	return handler
}

func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Get("/overview", h.overview)
	r.Get("/timeseries", h.timeSeries)
	r.Get("/usage", h.usageBreakdown)
	r.Get("/platforms", h.platformBreakdown)
	r.Get("/streams/{sessionID}", h.streamSummary)
	if h.metrics != nil {
		r.Get("/viewers", h.viewers)
		r.Get("/latency", h.latency)
		r.Get("/cost", h.cost)
	}
	if h.webTraffic != nil {
		r.Get("/web-traffic", h.webTrafficReport)
	}
}

func (h *Handler) webTrafficReport(w http.ResponseWriter, r *http.Request) {
	tenantID, period, ok := h.authorizeAndPeriod(w, r)
	if !ok {
		return
	}
	if values, present := r.URL.Query()["bucket"]; present {
		if len(values) != 1 || values[0] == "" {
			h.writeResult(w, nil, domain.ErrInvalidQuery)
			return
		}
		period.Bucket = values[0]
	}
	result, err := h.webTraffic.Report(r.Context(), tenantID, period)
	h.writeResult(w, result, err)
}

func (h *Handler) overview(w http.ResponseWriter, r *http.Request) {
	tenantID, period, ok := h.authorizeAndPeriod(w, r)
	if !ok {
		return
	}
	result, err := h.service.Overview(r.Context(), tenantID, period)
	h.writeResult(w, result, err)
}

func (h *Handler) timeSeries(w http.ResponseWriter, r *http.Request) {
	tenantID, period, ok := h.authorizeAndPeriod(w, r)
	if !ok {
		return
	}
	result, err := h.service.TimeSeries(r.Context(), tenantID, r.URL.Query().Get("metric"), r.URL.Query().Get("interval"), period)
	h.writeResult(w, map[string]any{"metric": strings.ToLower(defaultString(r.URL.Query().Get("metric"), "engagements")), "interval": strings.ToLower(defaultString(r.URL.Query().Get("interval"), "day")), "points": result}, err)
}

func (h *Handler) usageBreakdown(w http.ResponseWriter, r *http.Request) {
	tenantID, period, ok := h.authorizeAndPeriod(w, r)
	if !ok {
		return
	}
	result, err := h.service.UsageBreakdown(r.Context(), tenantID, period)
	h.writeResult(w, result, err)
}

func (h *Handler) platformBreakdown(w http.ResponseWriter, r *http.Request) {
	tenantID, period, ok := h.authorizeAndPeriod(w, r)
	if !ok {
		return
	}
	result, err := h.service.PlatformBreakdown(r.Context(), tenantID, period)
	h.writeResult(w, result, err)
}

func (h *Handler) streamSummary(w http.ResponseWriter, r *http.Request) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	if !pkgmiddleware.HasTenant(r.Context(), tenantID) {
		writeError(w, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền truy cập không gian làm việc này")
		return
	}
	sessionID := strings.TrimSpace(chi.URLParam(r, "sessionID"))
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "SESSION_REQUIRED", "Thiếu mã phiên livestream")
		return
	}
	result, err := h.service.StreamSummary(r.Context(), tenantID, sessionID)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "STREAM_NOT_FOUND", "Không tìm thấy dữ liệu phân tích của phiên livestream")
		return
	}
	h.writeResult(w, result, err)
}

func (h *Handler) authorizeAndPeriod(w http.ResponseWriter, r *http.Request) (string, domain.TimeRange, bool) {
	tenantID := strings.TrimSpace(chi.URLParam(r, "tenantID"))
	if !pkgmiddleware.HasTenant(r.Context(), tenantID) {
		writeError(w, http.StatusForbidden, "TENANT_FORBIDDEN", "Bạn không có quyền truy cập không gian làm việc này")
		return "", domain.TimeRange{}, false
	}
	period, err := parsePeriod(r, h.now(), h.maxRangeDays)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_TIME_RANGE", err.Error())
		return "", domain.TimeRange{}, false
	}
	return tenantID, period, true
}

func parsePeriod(r *http.Request, now time.Time, maxRangeDays int) (domain.TimeRange, error) {
	to := now.UTC()
	from := to.Add(-7 * 24 * time.Hour)
	var err error
	if raw := strings.TrimSpace(r.URL.Query().Get("from")); raw != "" {
		from, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return domain.TimeRange{}, errors.New("Tham số from phải theo chuẩn RFC3339")
		}
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("to")); raw != "" {
		to, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return domain.TimeRange{}, errors.New("Tham số to phải theo chuẩn RFC3339")
		}
	}
	from, to = from.UTC(), to.UTC()
	if !from.Before(to) {
		return domain.TimeRange{}, errors.New("Thời điểm from phải nhỏ hơn to")
	}
	if to.Sub(from) > time.Duration(maxRangeDays)*24*time.Hour {
		return domain.TimeRange{}, errors.New("Khoảng thời gian truy vấn vượt giới hạn cho phép")
	}
	return domain.TimeRange{From: from, To: to}, nil
}

func (h *Handler) writeResult(w http.ResponseWriter, result any, err error) {
	if err != nil {
		if errors.Is(err, domain.ErrInvalidQuery) {
			writeError(w, http.StatusBadRequest, "INVALID_ANALYTICS_QUERY", "Chỉ số hoặc khoảng thời gian tổng hợp không hợp lệ")
			return
		}
		writeError(w, http.StatusInternalServerError, "ANALYTICS_QUERY_FAILED", "Không thể truy vấn dữ liệu phân tích")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": result})
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return strings.TrimSpace(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"success": false, "error": map[string]string{"code": code, "message": message}})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		status = http.StatusInternalServerError
		body = []byte(`{"success":false,"error":{"code":"JSON_ENCODING_FAILED","message":"Không thể mã hóa phản hồi phân tích"}}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}
