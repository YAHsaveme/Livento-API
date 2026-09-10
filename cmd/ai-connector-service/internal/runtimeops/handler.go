package runtimeops

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/response"
)

type Options struct {
	Origin      string
	ViewerToken string
	AdminToken  string
	UserIDs     []string
	Production  bool
	Logger      *slog.Logger
}

type Handler struct {
	opts       Options
	catalog    Catalog
	operations map[string]Operation
	users      map[string]bool
	client     *http.Client
	enabled    bool
}

func New(opts Options) *Handler {
	h := &Handler{opts: opts, operations: map[string]Operation{}, users: map[string]bool{},
		client: &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }},
	}
	if h.opts.Logger == nil {
		h.opts.Logger = slog.Default()
	}
	for _, id := range opts.UserIDs {
		if id = strings.TrimSpace(id); id != "" {
			h.users[id] = true
		}
	}
	origin, err := url.Parse(strings.TrimRight(strings.TrimSpace(opts.Origin), "/"))
	if err != nil || origin.Host == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" ||
		(origin.Path != "" && origin.Path != "/api/v1") ||
		(origin.Scheme != "https" && (opts.Production || origin.Scheme != "http")) {
		return h
	}
	origin.Path = ""
	h.opts.Origin = strings.TrimRight(origin.String(), "/")
	h.catalog, err = loadCatalog()
	if err != nil {
		return h
	}
	for _, op := range h.catalog.Operations {
		h.operations[op.ID] = op
	}
	h.enabled = len(h.users) > 0 && strings.TrimSpace(opts.ViewerToken) != ""
	return h
}

func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Use(h.authorize)
	r.Get("/capabilities", func(w http.ResponseWriter, r *http.Request) {
		response.JSON(w, r, http.StatusOK, h.catalog)
	})
	r.Post("/execute", h.Execute)
}

func (h *Handler) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !h.enabled {
			response.Error(w, r, 503, "AI_OPERATIONS_DISABLED", "AI operations has not been configured")
			return
		}
		if !h.users[middleware.GetUserID(r.Context())] {
			response.Error(w, r, 403, "AI_OPERATOR_REQUIRED", "This account is not a platform AI operator")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type execution struct {
	OperationID    string            `json:"operation_id"`
	Parameters     map[string]string `json:"parameters"`
	Query          map[string]string `json:"query"`
	Body           json.RawMessage   `json:"body"`
	IdempotencyKey string            `json:"idempotency_key"`
}

func (h *Handler) Execute(w http.ResponseWriter, r *http.Request) {
	var input execution
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		response.Error(w, r, 400, "INVALID_INPUT", "Invalid AI operation request")
		return
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		response.Error(w, r, 400, "INVALID_INPUT", "Expected one JSON request")
		return
	}
	op, exists := h.operations[input.OperationID]
	if !exists {
		response.Error(w, r, 400, "UNKNOWN_OPERATION", "Operation is not in the reviewed AI contract")
		return
	}
	path, err := operationPath(op, input.Parameters, input.Query)
	if err != nil {
		response.Error(w, r, 400, "INVALID_PARAMETERS", err.Error())
		return
	}
	if op.BodyRequired && (len(input.Body) == 0 || string(input.Body) == "null") {
		response.Error(w, r, 400, "BODY_REQUIRED", "This operation requires input")
		return
	}
	if len(input.IdempotencyKey) > 128 || strings.ContainsAny(input.IdempotencyKey, "\r\n") {
		response.Error(w, r, 400, "INVALID_IDEMPOTENCY_KEY", "Invalid request identity")
		return
	}
	// AI approvals bind to the authenticated human, never an actor supplied by a browser.
	if strings.HasSuffix(op.Path, "/approve") || strings.HasSuffix(op.Path, "/approve-batch") {
		var body map[string]any
		if json.Unmarshal(input.Body, &body) != nil || body == nil {
			response.Error(w, r, 400, "INVALID_BODY", "Approval requires an object")
			return
		}
		body["actor"] = middleware.GetUserID(r.Context())
		input.Body, _ = json.Marshal(body)
	}
	h.forward(w, r, op, path, input)
}
