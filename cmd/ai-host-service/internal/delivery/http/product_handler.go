package http

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
)

type productHandler struct {
	usecase domain.ProductUsecase
}

// NewProductHandler mounts the product catalog under /api/v1/workspaces/{tenantID}/products.
// Reading is open to every workspace member; changing products, claims and a session's product set,
// and approving claims, needs owner or admin (a claim is what the AI may say, so a person approves it).
func NewProductHandler(r chi.Router, usecase domain.ProductUsecase) {
	h := &productHandler{usecase: usecase}
	manage := middleware.RequireRole("owner", "admin")

	r.Get("/", h.list)
	r.With(manage).Post("/", h.create)
	r.Get("/sessions/{sessionID}", h.getSession)
	r.With(manage).Put("/sessions/{sessionID}", h.setSession)
	r.Get("/{productID}", h.get)
	r.With(manage).Put("/{productID}", h.update)
	r.With(manage).Delete("/{productID}", h.archive)
	r.With(manage).Post("/{productID}/claims", h.createClaim)
	r.With(manage).Put("/{productID}/claims/{claimID}", h.updateClaim)
}

const maxProductBody = 32 << 10

func decodeBody(w http.ResponseWriter, r *http.Request, into any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxProductBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		respondError(w, http.StatusBadRequest, "invalid request payload")
		return false
	}
	return true
}

func writeProductError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrProductNotFound), errors.Is(err, domain.ErrClaimNotFound), errors.Is(err, domain.ErrSessionNotFound):
		respondError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrSKUTaken), errors.Is(err, domain.ErrSessionLocked):
		respondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrProductInvalid):
		respondError(w, http.StatusBadRequest, err.Error())
	default:
		respondError(w, http.StatusInternalServerError, "could not complete the request")
	}
}

func (h *productHandler) list(w http.ResponseWriter, r *http.Request) {
	products, err := h.usecase.ListProducts(r.Context(), getTenantID(r), r.URL.Query().Get("include_archived") == "true")
	if err != nil {
		writeProductError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, products)
}

func (h *productHandler) get(w http.ResponseWriter, r *http.Request) {
	product, err := h.usecase.GetProduct(r.Context(), getTenantID(r), chi.URLParam(r, "productID"))
	if err != nil {
		writeProductError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, product)
}

func (h *productHandler) create(w http.ResponseWriter, r *http.Request) {
	var in domain.ProductInput
	if !decodeBody(w, r, &in) {
		return
	}
	product, err := h.usecase.CreateProduct(r.Context(), getTenantID(r), getUserID(r), in)
	if err != nil {
		writeProductError(w, err)
		return
	}
	respondJSON(w, http.StatusCreated, product)
}

func (h *productHandler) update(w http.ResponseWriter, r *http.Request) {
	var in domain.ProductInput
	if !decodeBody(w, r, &in) {
		return
	}
	product, err := h.usecase.UpdateProduct(r.Context(), getTenantID(r), chi.URLParam(r, "productID"), in)
	if err != nil {
		writeProductError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, product)
}

func (h *productHandler) archive(w http.ResponseWriter, r *http.Request) {
	product, err := h.usecase.ArchiveProduct(r.Context(), getTenantID(r), chi.URLParam(r, "productID"))
	if err != nil {
		writeProductError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, product)
}

func (h *productHandler) createClaim(w http.ResponseWriter, r *http.Request) {
	var in domain.ClaimInput
	if !decodeBody(w, r, &in) {
		return
	}
	claim, err := h.usecase.CreateClaim(r.Context(), getTenantID(r), chi.URLParam(r, "productID"), getUserID(r), in)
	if err != nil {
		writeProductError(w, err)
		return
	}
	respondJSON(w, http.StatusCreated, claim)
}

func (h *productHandler) updateClaim(w http.ResponseWriter, r *http.Request) {
	var in domain.ClaimInput
	if !decodeBody(w, r, &in) {
		return
	}
	claim, err := h.usecase.UpdateClaim(r.Context(), getTenantID(r), chi.URLParam(r, "productID"), chi.URLParam(r, "claimID"), in)
	if err != nil {
		writeProductError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, claim)
}

func (h *productHandler) getSession(w http.ResponseWriter, r *http.Request) {
	result, err := h.usecase.GetSessionProducts(r.Context(), getTenantID(r), chi.URLParam(r, "sessionID"))
	if err != nil {
		writeProductError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

func (h *productHandler) setSession(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ProductIDs []string `json:"product_ids"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	result, err := h.usecase.SetSessionProducts(r.Context(), getTenantID(r), chi.URLParam(r, "sessionID"), in.ProductIDs)
	if err != nil {
		writeProductError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}
