package httpdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/admincommand"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

// WithMediaOrders installs the manual photo/video order flow (Group 2). Without it the routes answer 404.
func (h *Handler) WithMediaOrders(m *usecase.MediaOrders) *Handler {
	h.media = m
	return h
}

type mediaFileView struct {
	ID          string     `json:"id"`
	Role        string     `json:"role"`
	FileName    string     `json:"file_name"`
	ContentType string     `json:"content_type"`
	SizeBytes   int64      `json:"size_bytes"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	DeletedAt   *time.Time `json:"deleted_at"`
}

type mediaFixView struct {
	Reason         string     `json:"reason"`
	FileIDs        []string   `json:"file_ids"`
	Note           string     `json:"note"`
	Status         string     `json:"status"`
	DecisionReason *string    `json:"decision_reason"`
	DecidedAt      *time.Time `json:"decided_at"`
	CreatedAt      time.Time  `json:"created_at"`
}

type mediaEventView struct {
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	ActorKind string          `json:"actor_kind,omitempty"`
	ActorID   string          `json:"actor_id,omitempty"`
	Detail    json.RawMessage `json:"detail,omitempty"`
}

// mediaOrderView is the JSON of an order. The team-only fields are filled only for the team routes.
type mediaOrderView struct {
	ID            string           `json:"id"`
	Code          string           `json:"code"`
	OrderType     string           `json:"order_type"`
	Quantity      int              `json:"quantity"`
	UnitsCharged  int              `json:"units_charged"`
	UnitKind      string           `json:"unit_kind"`
	Status        string           `json:"status"`
	Form          json.RawMessage  `json:"form"`
	InfoRequest   *string          `json:"info_request"`
	DeliveryNote  *string          `json:"delivery_note"`
	DeliveredAt   *time.Time       `json:"delivered_at"`
	FixDeadline   *time.Time       `json:"fix_deadline"`
	FilesExpireAt *time.Time       `json:"files_expire_at"`
	RefundState   *string          `json:"refund_state"`
	RefundReason  *string          `json:"refund_reason"`
	CreatedAt     time.Time        `json:"created_at"`
	UpdatedAt     time.Time        `json:"updated_at"`
	Files         []mediaFileView  `json:"files,omitempty"`
	FixRequest    *mediaFixView    `json:"fix_request,omitempty"`
	History       []mediaEventView `json:"history,omitempty"`
	TenantID      string           `json:"tenant_id,omitempty"`
	CreatedBy     string           `json:"created_by,omitempty"`
	Assignee      *string          `json:"assignee,omitempty"`
	ClaimedAt     *time.Time       `json:"claimed_at,omitempty"`
	Version       int              `json:"version,omitempty"`
}

func (h *Handler) mediaView(o *domain.MediaOrder, team bool) mediaOrderView {
	v := mediaOrderView{ID: o.ID, Code: domain.OrderCode(o.ID), OrderType: o.OrderType, Quantity: o.Quantity, UnitsCharged: o.UnitsCharged, UnitKind: domain.MediaUnitKind(o.OrderType),
		Status: o.Status, Form: o.Form, InfoRequest: o.InfoRequest, DeliveryNote: o.DeliveryNote, DeliveredAt: o.DeliveredAt,
		RefundState: o.RefundState, RefundReason: o.RefundReason, CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt}
	if o.Status == domain.MediaStatusDelivered && o.DeliveredAt != nil {
		d := o.DeliveredAt.Add(h.media.FixWindow())
		v.FixDeadline = &d
	}
	if o.FilesPurgedAt == nil {
		v.FilesExpireAt = o.PurgeAfter
	}
	for _, f := range o.Files {
		v.Files = append(v.Files, mediaFileView{ID: f.ID, Role: f.Role, FileName: f.FileName, ContentType: f.ContentType, SizeBytes: f.SizeBytes, Status: f.Status, CreatedAt: f.CreatedAt, DeletedAt: f.DeletedAt})
	}
	if fx := o.FixRequest; fx != nil {
		v.FixRequest = &mediaFixView{Reason: fx.Reason, FileIDs: fx.FileIDs, Note: fx.Note, Status: fx.Status, DecisionReason: fx.DecisionReason, DecidedAt: fx.DecidedAt, CreatedAt: fx.CreatedAt}
	}
	for _, e := range o.Events {
		ev := mediaEventView{Type: e.EventType, CreatedAt: e.CreatedAt}
		if team {
			ev.ActorKind, ev.ActorID, ev.Detail = e.ActorKind, e.ActorID, e.Detail
		}
		v.History = append(v.History, ev)
	}
	if team {
		v.TenantID, v.CreatedBy, v.Assignee, v.ClaimedAt, v.Version = o.TenantID, o.CreatedBy, o.Assignee, o.ClaimedAt, o.Version
	}
	return v
}

func (h *Handler) mediaViews(rows []domain.MediaOrder, team bool) []mediaOrderView {
	out := make([]mediaOrderView, 0, len(rows))
	for i := range rows {
		out = append(out, h.mediaView(&rows[i], team))
	}
	return out
}

func (h *Handler) mediaError(w http.ResponseWriter, r *http.Request, err error) {
	var fe *domain.FieldError
	switch {
	case errors.As(err, &fe):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", fe.Error())
	case errors.Is(err, domain.ErrMediaDisabled):
		response.Error(w, r, http.StatusNotFound, "MEDIA_ORDERS_DISABLED", "Tính năng đặt ảnh/video chưa được bật.")
	case errors.Is(err, domain.ErrUnitsInsufficient):
		// The answer names the kind that was short: PHOTO_UNITS_INSUFFICIENT or VIDEO_UNITS_INSUFFICIENT.
		var short *domain.InsufficientUnitsError
		if errors.As(err, &short) && short.Kind == domain.MediaTypeVideo {
			response.Error(w, r, http.StatusConflict, "VIDEO_UNITS_INSUFFICIENT", "Bạn không còn đủ lượt tạo video để đặt đơn này.")
		} else {
			response.Error(w, r, http.StatusConflict, "PHOTO_UNITS_INSUFFICIENT", "Bạn không còn đủ lượt tạo ảnh để đặt đơn này.")
		}
	case errors.Is(err, domain.ErrUnitsUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "UNITS_UNAVAILABLE", "Chưa thể xử lý lượt tạo ảnh/video lúc này. Vui lòng thử lại.")
	case errors.Is(err, domain.ErrIdempotencyConflict):
		response.Error(w, r, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Khóa retry đã dùng cho đơn khác.")
	case errors.Is(err, domain.ErrAlreadyClaimed):
		response.Error(w, r, http.StatusConflict, "ORDER_ALREADY_CLAIMED", "Đơn đã có người nhận.")
	case errors.Is(err, domain.ErrStateConflict):
		response.Error(w, r, http.StatusConflict, "ORDER_STATE_CONFLICT", "Trạng thái đơn không cho phép thao tác này.")
	case errors.Is(err, domain.ErrFixWindowClosed):
		response.Error(w, r, http.StatusConflict, "FIX_WINDOW_CLOSED", "Đã quá 7 ngày kể từ khi giao đơn.")
	case errors.Is(err, domain.ErrFixAlreadyRequested):
		response.Error(w, r, http.StatusConflict, "FIX_ALREADY_REQUESTED", "Đơn này đã dùng quyền yêu cầu sửa.")
	case errors.Is(err, domain.ErrFileInvalid):
		response.Error(w, r, http.StatusUnprocessableEntity, "FILE_INVALID", "Tệp chưa tải lên, sai loại hoặc quá dung lượng.")
	case errors.Is(err, domain.ErrFileExpired):
		response.Error(w, r, http.StatusGone, "FILE_EXPIRED", "Tệp đã bị xóa theo chính sách lưu trữ.")
	case errors.Is(err, domain.ErrStorageUnavailable):
		response.Error(w, r, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "Kho lưu trữ tạm thời không khả dụng.")
	case errors.Is(err, domain.ErrInvalidInput):
		response.Error(w, r, http.StatusBadRequest, "VALIDATION_ERROR", "Dữ liệu chưa hợp lệ")
	case errors.Is(err, domain.ErrForbidden):
		response.Error(w, r, http.StatusForbidden, "FORBIDDEN", "Bạn không có quyền truy cập dữ liệu này")
	case errors.Is(err, domain.ErrNotFound):
		response.Error(w, r, http.StatusNotFound, "NOT_FOUND", "Không tìm thấy dữ liệu")
	default:
		response.Error(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", "Hệ thống chưa thể hoàn tất yêu cầu")
	}
}

// mediaGate answers 404 when the feature is off.
func (h *Handler) mediaGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.media.Enabled() {
			h.mediaError(w, r, domain.ErrMediaDisabled)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}
}

func mediaPaging(q url.Values, allowed ...string) (limit, offset int, ok bool) {
	limit = 25
	known := map[string]bool{"limit": true, "offset": true}
	for _, a := range allowed {
		known[a] = true
	}
	for k, v := range q {
		if !known[k] || len(v) != 1 {
			return 0, 0, false
		}
	}
	var err error
	if q.Has("limit") {
		if limit, err = strconv.Atoi(q.Get("limit")); err != nil || limit < 1 || limit > 100 {
			return 0, 0, false
		}
	}
	if q.Has("offset") {
		if offset, err = strconv.Atoi(q.Get("offset")); err != nil || offset < 0 || offset > 100000 {
			return 0, 0, false
		}
	}
	return limit, offset, true
}

var mediaStatuses = map[string]bool{domain.MediaStatusNew: true, domain.MediaStatusInProgress: true, domain.MediaStatusNeedsInfo: true,
	domain.MediaStatusDelivered: true, domain.MediaStatusRedoInProgress: true, domain.MediaStatusRefunded: true, domain.MediaStatusCancelled: true}

func mediaStatusFilter(raw string) ([]string, bool) {
	if raw == "" {
		return nil, true
	}
	list := strings.Split(raw, ",")
	for _, s := range list {
		if !mediaStatuses[s] {
			return nil, false
		}
	}
	return list, true
}

func (h *Handler) registerMediaOrders(router chi.Router) {
	router.Route("/api/v1/workspaces/{tenantID}/media-orders", func(r chi.Router) {
		r.Use(customerJSONErrors)
		r.Use(middleware.Auth(h.jwt))
		r.Use(middleware.WorkspaceContext)
		r.Get("/config", h.mediaConfig)
		r.Post("/uploads", h.mediaGate(h.mediaUpload))
		r.Post("/", h.mediaGate(h.mediaSubmit))
		r.Get("/", h.mediaGate(h.mediaList))
		r.Get("/{orderID}", h.mediaGate(h.mediaGet))
		r.Get("/{orderID}/files/{fileID}/download", h.mediaGate(h.mediaDownload))
		r.Post("/{orderID}/cancel", h.mediaGate(h.mediaCancel))
		r.Post("/{orderID}/reply", h.mediaGate(h.mediaReply))
		r.Post("/{orderID}/fix-request", h.mediaGate(h.mediaFix))
	})
	router.Route("/internal/v1/admin/media-orders", func(r chi.Router) {
		r.Use(admincommand.RequireInternal)
		r.Use(h.mediaTeamAuth)
		r.Get("/", h.mediaGate(h.teamList))
		r.Get("/{orderID}", h.mediaGate(h.teamGet))
		r.Get("/{orderID}/files/{fileID}/download", h.mediaGate(h.teamDownload))
		r.Post("/{orderID}/claim", h.mediaGate(h.teamClaim))
		r.Post("/{orderID}/needs-info", h.mediaGate(h.teamNeedsInfo))
		r.Post("/{orderID}/result-uploads", h.mediaGate(h.teamResultUpload))
		r.Post("/{orderID}/results", h.mediaGate(h.teamResults))
		r.Post("/{orderID}/deliver", h.mediaGate(h.teamDeliver))
		r.Post("/{orderID}/fix-decision", h.mediaGate(h.teamFixDecision))
		r.Post("/{orderID}/refund", h.mediaGate(h.teamRefund))
		r.Get("/{orderID}/notes", h.mediaGate(h.teamNotes))
		r.Post("/{orderID}/notes", h.mediaGate(h.teamAddNote))
	})
}

// ---- customer ----

func (h *Handler) mediaConfig(w http.ResponseWriter, r *http.Request) {
	if !h.media.Enabled() {
		response.JSON(w, r, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	cfg := domain.MediaFormConfig()
	for k, v := range map[string]any{
		"enabled":            h.media.Enabled(),
		"max_photo_quantity": domain.MaxPhotoQuantity, "max_video_quantity": domain.MaxVideoQuantity,
		"max_photo_inputs": domain.MaxPhotoInputs, "max_video_inputs": domain.MaxVideoInputs, "max_input_bytes": domain.MaxInputBytes,
		"input_content_types": []string{"image/jpeg", "image/png", "image/webp"},
		"fix_window_days":     int(h.media.FixWindow().Hours() / 24), "retention_days": h.media.RetentionDays(),
	} {
		cfg[k] = v
	}
	response.JSON(w, r, http.StatusOK, cfg)
}

type mediaUploadRequest struct {
	FileName    string `json:"file_name"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Kind        string `json:"kind,omitempty"` // product (default), reference, logo, reference_video
}

func (h *Handler) writeTicket(w http.ResponseWriter, r *http.Request, t *usecase.UploadTicket, err error) {
	if err != nil {
		h.mediaError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, map[string]any{"file_id": t.FileID, "upload_url": t.UploadURL, "method": "PUT", "headers": t.Headers, "expires_at": t.ExpiresAt})
}

func (h *Handler) mediaUpload(w http.ResponseWriter, r *http.Request) {
	var in mediaUploadRequest
	if decodeJSON(w, r, &in) != nil {
		h.mediaError(w, r, domain.ErrInvalidInput)
		return
	}
	t, err := h.media.PresignInputKind(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), in.Kind, in.FileName, in.ContentType, in.SizeBytes)
	h.writeTicket(w, r, t, err)
}

func (h *Handler) mediaSubmit(w http.ResponseWriter, r *http.Request) {
	var in usecase.SubmitInput
	if decodeJSON(w, r, &in) != nil {
		h.mediaError(w, r, domain.ErrInvalidInput)
		return
	}
	o, replayed, err := h.media.SubmitOrder(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), r.Header.Get("Idempotency-Key"), in)
	if err != nil {
		h.mediaError(w, r, err)
		return
	}
	status := http.StatusCreated
	if replayed {
		status = http.StatusOK
	}
	response.JSON(w, r, status, h.mediaView(o, false))
}

func (h *Handler) mediaList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset, ok := mediaPaging(q, "status")
	statuses, ok2 := mediaStatusFilter(q.Get("status"))
	if !ok || !ok2 {
		h.mediaError(w, r, domain.ErrInvalidInput)
		return
	}
	rows, more, err := h.media.ListMine(r.Context(), chi.URLParam(r, "tenantID"), statuses, limit, offset)
	if err != nil {
		h.mediaError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"orders": h.mediaViews(rows, false), "limit": limit, "offset": offset, "has_more": more})
}

func (h *Handler) mediaGet(w http.ResponseWriter, r *http.Request) {
	o, err := h.media.GetMine(r.Context(), chi.URLParam(r, "tenantID"), chi.URLParam(r, "orderID"))
	h.writeOrder(w, r, o, err, false)
}

func (h *Handler) writeOrder(w http.ResponseWriter, r *http.Request, o *domain.MediaOrder, err error, team bool) {
	if err != nil {
		h.mediaError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, h.mediaView(o, team))
}

func (h *Handler) writeLink(w http.ResponseWriter, r *http.Request, l *usecase.DownloadLink, err error) {
	if err != nil {
		h.mediaError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"url": l.URL, "file_name": l.FileName, "expires_at": l.ExpiresAt})
}

func (h *Handler) mediaDownload(w http.ResponseWriter, r *http.Request) {
	l, err := h.media.Download(r.Context(), chi.URLParam(r, "tenantID"), chi.URLParam(r, "orderID"), chi.URLParam(r, "fileID"))
	h.writeLink(w, r, l, err)
}

func (h *Handler) mediaCancel(w http.ResponseWriter, r *http.Request) {
	o, err := h.media.Cancel(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), chi.URLParam(r, "orderID"))
	h.writeOrder(w, r, o, err, false)
}

func (h *Handler) mediaReply(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Message string   `json:"message"`
		FileIDs []string `json:"file_ids"`
	}
	if decodeJSON(w, r, &in) != nil {
		h.mediaError(w, r, domain.ErrInvalidInput)
		return
	}
	o, err := h.media.Reply(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), chi.URLParam(r, "orderID"), in.Message, in.FileIDs)
	h.writeOrder(w, r, o, err, false)
}

func (h *Handler) mediaFix(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason  string   `json:"reason"`
		FileIDs []string `json:"file_ids"`
		Note    string   `json:"note"`
	}
	if decodeJSON(w, r, &in) != nil {
		h.mediaError(w, r, domain.ErrInvalidInput)
		return
	}
	o, err := h.media.RequestFix(r.Context(), chi.URLParam(r, "tenantID"), middleware.GetUserID(r.Context()), chi.URLParam(r, "orderID"), in.Reason, in.Note, in.FileIDs)
	if err != nil {
		h.mediaError(w, r, err)
		return
	}
	full, err := h.media.GetMine(r.Context(), o.TenantID, o.ID)
	h.writeOrder(w, r, full, err, false)
}

// ---- team (internal; the platform-admin service forwards the operator's token) ----

type mediaActorKey struct{}

func (h *Handler) mediaTeamAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var check admincommand.SessionCheck
		if h.usecase != nil {
			check = h.usecase.BusinessProfileSessionCheck()
		}
		a, status := admincommand.Authorize(r, admincommand.FromEnv("LIVENTO_PLATFORM_ADMIN_MEDIA_ORDERS_SUBJECTS"), check, time.Now().UTC())
		if status != 0 {
			admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), mediaActorKey{}, a.Subject)))
	})
}

func operatorOf(r *http.Request) string {
	s, _ := r.Context().Value(mediaActorKey{}).(string)
	return s
}

// teamOrderID rejects a non-UUID path id before it reaches the database.
func (h *Handler) teamOrderID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := chi.URLParam(r, "orderID")
	if !admincommand.ValidID(id) {
		h.mediaError(w, r, domain.ErrNotFound)
		return "", false
	}
	return id, true
}

func (h *Handler) teamList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset, ok := mediaPaging(q, "status", "order_type", "assignee", "tenant_id", "sort")
	statuses, ok2 := mediaStatusFilter(q.Get("status"))
	f := domain.MediaOrderFilter{Statuses: statuses, OrderType: q.Get("order_type"), Assignee: q.Get("assignee"), TenantID: q.Get("tenant_id"), Newest: q.Get("sort") == "newest", Limit: limit, Offset: offset}
	if f.Assignee == "me" {
		f.Assignee = operatorOf(r)
	}
	if !ok || !ok2 || (f.OrderType != "" && domain.MediaUnitKind(f.OrderType) == "") ||
		(f.Assignee != "" && f.Assignee != "unassigned" && !admincommand.ValidID(f.Assignee)) ||
		(f.TenantID != "" && !admincommand.ValidID(f.TenantID)) || (q.Has("sort") && q.Get("sort") != "newest" && q.Get("sort") != "oldest") {
		h.mediaError(w, r, domain.ErrInvalidInput)
		return
	}
	rows, more, err := h.media.TeamList(r.Context(), f)
	if err != nil {
		h.mediaError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"orders": h.mediaViews(rows, true), "limit": limit, "offset": offset, "has_more": more})
}

func (h *Handler) teamGet(w http.ResponseWriter, r *http.Request) {
	if id, ok := h.teamOrderID(w, r); ok {
		o, err := h.media.TeamGet(r.Context(), id)
		h.writeOrder(w, r, o, err, true)
	}
}

func (h *Handler) teamDownload(w http.ResponseWriter, r *http.Request) {
	if id, ok := h.teamOrderID(w, r); ok {
		l, err := h.media.Download(r.Context(), "", id, chi.URLParam(r, "fileID"))
		h.writeLink(w, r, l, err)
	}
}

// teamAct runs one team command with an optional JSON body and answers with the full order.
func (h *Handler) teamAct(w http.ResponseWriter, r *http.Request, body any, run func(ctx context.Context, id, op string) (*domain.MediaOrder, error)) {
	id, ok := h.teamOrderID(w, r)
	if !ok {
		return
	}
	if body != nil && decodeJSON(w, r, body) != nil {
		h.mediaError(w, r, domain.ErrInvalidInput)
		return
	}
	if _, err := run(r.Context(), id, operatorOf(r)); err != nil {
		h.mediaError(w, r, err)
		return
	}
	o, err := h.media.TeamGet(r.Context(), id)
	h.writeOrder(w, r, o, err, true)
}

func (h *Handler) teamClaim(w http.ResponseWriter, r *http.Request) {
	h.teamAct(w, r, nil, h.media.Claim)
}

func (h *Handler) teamNeedsInfo(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Message string `json:"message"`
	}
	h.teamAct(w, r, &in, func(ctx context.Context, id, op string) (*domain.MediaOrder, error) {
		return h.media.NeedsInfo(ctx, id, op, in.Message)
	})
}

func (h *Handler) teamResults(w http.ResponseWriter, r *http.Request) {
	var in struct {
		FileIDs []string `json:"file_ids"`
	}
	h.teamAct(w, r, &in, func(ctx context.Context, id, op string) (*domain.MediaOrder, error) {
		return h.media.AttachResults(ctx, id, op, in.FileIDs)
	})
}

func (h *Handler) teamDeliver(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Note string `json:"note"`
	}
	h.teamAct(w, r, &in, func(ctx context.Context, id, op string) (*domain.MediaOrder, error) {
		return h.media.Deliver(ctx, id, op, in.Note)
	})
}

func (h *Handler) teamFixDecision(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	h.teamAct(w, r, &in, func(ctx context.Context, id, op string) (*domain.MediaOrder, error) {
		if in.Decision != "accept" && in.Decision != "reject" {
			return nil, &domain.FieldError{Field: "decision", Reason: "must be accept or reject"}
		}
		return h.media.DecideFix(ctx, id, op, in.Decision == "accept", in.Reason)
	})
}

func (h *Handler) teamRefund(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Reason string `json:"reason"`
	}
	h.teamAct(w, r, &in, func(ctx context.Context, id, op string) (*domain.MediaOrder, error) {
		return h.media.Refund(ctx, id, op, in.Reason)
	})
}

type mediaNoteView struct {
	ID        int64     `json:"id"`
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

func noteView(n domain.MediaOrderNote) mediaNoteView {
	return mediaNoteView{ID: n.ID, Author: n.Author, Text: n.Body, CreatedAt: n.CreatedAt}
}

func (h *Handler) teamNotes(w http.ResponseWriter, r *http.Request) {
	id, ok := h.teamOrderID(w, r)
	if !ok {
		return
	}
	rows, err := h.media.Notes(r.Context(), id)
	if err != nil {
		h.mediaError(w, r, err)
		return
	}
	out := make([]mediaNoteView, 0, len(rows))
	for _, n := range rows {
		out = append(out, noteView(n))
	}
	response.JSON(w, r, http.StatusOK, map[string]any{"notes": out})
}

func (h *Handler) teamAddNote(w http.ResponseWriter, r *http.Request) {
	id, ok := h.teamOrderID(w, r)
	if !ok {
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	if decodeJSON(w, r, &in) != nil {
		h.mediaError(w, r, domain.ErrInvalidInput)
		return
	}
	n, err := h.media.AddNote(r.Context(), id, operatorOf(r), in.Text)
	if err != nil {
		h.mediaError(w, r, err)
		return
	}
	response.JSON(w, r, http.StatusCreated, noteView(*n))
}

func (h *Handler) teamResultUpload(w http.ResponseWriter, r *http.Request) {
	id, ok := h.teamOrderID(w, r)
	if !ok {
		return
	}
	var in mediaUploadRequest
	if decodeJSON(w, r, &in) != nil {
		h.mediaError(w, r, domain.ErrInvalidInput)
		return
	}
	t, err := h.media.ResultUpload(r.Context(), id, operatorOf(r), in.FileName, in.ContentType, in.SizeBytes)
	h.writeTicket(w, r, t, err)
}
