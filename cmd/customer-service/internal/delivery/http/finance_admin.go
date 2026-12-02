package httpdelivery

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/admincommand"
)

// Finance owner routes (OC3 ADR-003/004/006/009). Called by platform-admin-service with the internal secret AND the
// operator's own platform-admin token: this service re-verifies the operator, the per-command grant and the live
// session itself (admincommand.Authorize), so a leaked internal secret alone cannot act as an operator.
const (
	GrantFinanceReconcile = "LIVENTO_PLATFORM_ADMIN_FINANCE_RECONCILE_SUBJECTS"
	GrantFinanceApprove   = "LIVENTO_PLATFORM_ADMIN_FINANCE_APPROVE_SUBJECTS"
	GrantFinanceEvidence  = "LIVENTO_PLATFORM_ADMIN_FINANCE_EVIDENCE_SUBJECTS"
)

// WithFinance enables the finance owner routes; without it they answer 503.
func (h *Handler) WithFinance(f *usecase.Finance, check admincommand.SessionCheck) *Handler {
	h.finance, h.financeSession = f, check
	return h
}

func (h *Handler) registerFinanceAdmin(router chi.Router) {
	router.Route("/internal/v1/admin/finance", func(r chi.Router) {
		r.Use(admincommand.RequireInternal)
		r.Post("/evidence", h.financeUploadEvidence)
		r.Get("/evidence/{id}", h.financeReadEvidence)
		r.Post("/evidence/{id}/links", h.financeLinkEvidence)
		r.Post("/claims", h.financeProposeClaim)
		r.Get("/claims/{id}", h.financeGetClaim)
		r.Post("/claims/{id}/approve", h.financeApproveClaim)
		r.Post("/claims/{id}/reject", h.financeRejectClaim)
		r.Post("/review-items/{id}/resolve", h.financeResolveReview)
		r.Post("/tenants/{id}/classification", h.financeClassifyTenant)
	})
}

// financeActor authorizes the operator for ANY of the given grants. 0 means authorized.
func (h *Handler) financeActor(r *http.Request, grants ...string) (domain.FinanceActor, int) {
	if h.finance == nil {
		return domain.FinanceActor{}, http.StatusServiceUnavailable
	}
	status := http.StatusForbidden
	for _, grant := range grants {
		a, s := admincommand.Authorize(r, admincommand.FromEnv(grant), h.financeSession, time.Now().UTC())
		if s == 0 {
			return domain.FinanceActor{Subject: a.Subject, Session: a.Session}, 0
		}
		if s != http.StatusForbidden {
			status = s
		}
	}
	return domain.FinanceActor{}, status
}

func financeError(w http.ResponseWriter, err error) {
	var state *domain.ClaimStateError
	switch {
	case errors.As(err, &state):
		admincommand.Reply(w, http.StatusConflict, map[string]string{"code": state.Code})
	case errors.Is(err, domain.ErrFinanceDisabled):
		admincommand.Reply(w, http.StatusServiceUnavailable, map[string]string{"code": "FINANCE_COMMAND_DISABLED"})
	case errors.Is(err, domain.ErrBeneficiaryNotMatched):
		admincommand.Reply(w, http.StatusConflict, map[string]string{"code": "BENEFICIARY_NOT_APPROVED"})
	case errors.Is(err, domain.ErrClaimSameOperator):
		admincommand.Reply(w, http.StatusConflict, map[string]string{"code": "FOUR_EYES_REQUIRED"})
	case errors.Is(err, domain.ErrClaimNotProposed):
		admincommand.Reply(w, http.StatusConflict, map[string]string{"code": "CLAIM_ALREADY_DECIDED"})
	case errors.Is(err, domain.ErrClaimIdempotency):
		admincommand.Reply(w, http.StatusConflict, map[string]string{"code": "IDEMPOTENCY_KEY_REUSED"})
	case errors.Is(err, domain.ErrNotFound):
		admincommand.Reply(w, http.StatusNotFound, map[string]string{"code": "TARGET_NOT_FOUND"})
	case errors.Is(err, domain.ErrInvalidInput):
		admincommand.Reply(w, http.StatusBadRequest, map[string]string{"code": "INVALID_COMMAND"})
	default:
		admincommand.Reply(w, http.StatusServiceUnavailable, map[string]string{"code": "OWNER_UNAVAILABLE"})
	}
}

func financeDecode(w http.ResponseWriter, r *http.Request, out any) bool {
	if r.URL.RawQuery != "" {
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	d.DisallowUnknownFields()
	return d.Decode(out) == nil && d.Decode(&struct{}{}) == io.EOF
}

func timeoutCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 10*time.Second)
}

// financeUploadEvidence takes the raw document as the body (Content-Type = its media type) and its metadata in headers:
// X-Livento-Evidence-Kind, X-Livento-Filename (URL-encoded), optional X-Livento-Tenant-Id, X-Livento-Redaction-Of,
// X-Livento-Description (URL-encoded).
func (h *Handler) financeUploadEvidence(w http.ResponseWriter, r *http.Request) {
	a, status := h.financeActor(r, GrantFinanceReconcile)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	filename, ferr := url.QueryUnescape(r.Header.Get("X-Livento-Filename"))
	description, derr := url.QueryUnescape(r.Header.Get("X-Livento-Description"))
	if err != nil || ferr != nil || derr != nil || r.URL.RawQuery != "" {
		financeError(w, domain.ErrInvalidInput)
		return
	}
	content, err := io.ReadAll(http.MaxBytesReader(w, r.Body, usecase.MaxEvidenceBytes+1))
	if err != nil {
		admincommand.Reply(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "EVIDENCE_TOO_LARGE"})
		return
	}
	ctx, cancel := timeoutCtx(r)
	defer cancel()
	doc, err := h.finance.UploadEvidence(ctx, a, domain.EvidenceUpload{Kind: r.Header.Get("X-Livento-Evidence-Kind"), MediaType: mediaType,
		OriginalFilename: filename, Description: description, TenantID: r.Header.Get("X-Livento-Tenant-Id"),
		RedactionOf: r.Header.Get("X-Livento-Redaction-Of"), Content: content})
	if err != nil {
		financeError(w, err)
		return
	}
	code := http.StatusCreated
	if doc.Duplicate {
		code = http.StatusOK
	}
	admincommand.Reply(w, code, doc)
}

func (h *Handler) financeReadEvidence(w http.ResponseWriter, r *http.Request) {
	a, status := h.financeActor(r, GrantFinanceEvidence)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	ctx, cancel := timeoutCtx(r)
	defer cancel()
	doc, err := h.finance.ReadEvidence(ctx, a, chi.URLParam(r, "id"))
	if err != nil {
		financeError(w, err)
		return
	}
	w.Header().Set("Content-Type", doc.MediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(doc.Content)))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": doc.OriginalFilename}))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("X-Livento-Evidence-Sha256", doc.SHA256)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(doc.Content)
}

func (h *Handler) financeLinkEvidence(w http.ResponseWriter, r *http.Request) {
	a, status := h.financeActor(r, GrantFinanceReconcile)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	var in struct {
		TargetKind string `json:"target_kind"`
		TargetID   string `json:"target_id"`
	}
	if !financeDecode(w, r, &in) {
		financeError(w, domain.ErrInvalidInput)
		return
	}
	ctx, cancel := timeoutCtx(r)
	defer cancel()
	if err := h.finance.LinkEvidence(ctx, a, chi.URLParam(r, "id"), in.TargetKind, in.TargetID); err != nil {
		financeError(w, err)
		return
	}
	admincommand.Reply(w, http.StatusOK, map[string]string{"status": "linked"})
}

func (h *Handler) financeProposeClaim(w http.ResponseWriter, r *http.Request) {
	a, status := h.financeActor(r, GrantFinanceReconcile)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	var in domain.ManualClaimInput
	if !financeDecode(w, r, &in) {
		financeError(w, domain.ErrInvalidInput)
		return
	}
	ctx, cancel := timeoutCtx(r)
	defer cancel()
	claim, replayed, err := h.finance.ProposeClaim(ctx, a, r.Header.Get("Idempotency-Key"), in)
	if err != nil {
		financeError(w, err)
		return
	}
	code := http.StatusCreated
	if replayed {
		code = http.StatusOK
	}
	admincommand.Reply(w, code, claim)
}

func (h *Handler) financeGetClaim(w http.ResponseWriter, r *http.Request) {
	a, status := h.financeActor(r, GrantFinanceReconcile, GrantFinanceApprove)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	ctx, cancel := timeoutCtx(r)
	defer cancel()
	claim, err := h.finance.GetClaim(ctx, a, chi.URLParam(r, "id"))
	if err != nil {
		financeError(w, err)
		return
	}
	admincommand.Reply(w, http.StatusOK, claim)
}

func (h *Handler) financeApproveClaim(w http.ResponseWriter, r *http.Request) {
	a, status := h.financeActor(r, GrantFinanceApprove)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	if r.URL.RawQuery != "" {
		financeError(w, domain.ErrInvalidInput)
		return
	}
	ctx, cancel := timeoutCtx(r)
	defer cancel()
	claim, err := h.finance.ApproveClaim(ctx, a, chi.URLParam(r, "id"))
	if err != nil {
		var state *domain.ClaimStateError
		if errors.As(err, &state) && claim.State == "rejected" {
			admincommand.Reply(w, http.StatusConflict, map[string]any{"code": state.Code, "claim": claim})
			return
		}
		financeError(w, err)
		return
	}
	admincommand.Reply(w, http.StatusOK, claim)
}

func (h *Handler) financeRejectClaim(w http.ResponseWriter, r *http.Request) {
	a, status := h.financeActor(r, GrantFinanceApprove, GrantFinanceReconcile)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if !financeDecode(w, r, &in) {
		financeError(w, domain.ErrInvalidInput)
		return
	}
	ctx, cancel := timeoutCtx(r)
	defer cancel()
	claim, err := h.finance.RejectClaim(ctx, a, chi.URLParam(r, "id"), in.Reason)
	if err != nil {
		financeError(w, err)
		return
	}
	admincommand.Reply(w, http.StatusOK, claim)
}

func (h *Handler) financeResolveReview(w http.ResponseWriter, r *http.Request) {
	a, status := h.financeActor(r, GrantFinanceReconcile)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	var in struct {
		Resolution string `json:"resolution"`
	}
	if !financeDecode(w, r, &in) {
		financeError(w, domain.ErrInvalidInput)
		return
	}
	ctx, cancel := timeoutCtx(r)
	defer cancel()
	if err := h.finance.ResolveReviewItem(ctx, a, chi.URLParam(r, "id"), in.Resolution); err != nil {
		financeError(w, err)
		return
	}
	admincommand.Reply(w, http.StatusOK, map[string]string{"status": "resolved"})
}

func (h *Handler) financeClassifyTenant(w http.ResponseWriter, r *http.Request) {
	a, status := h.financeActor(r, GrantFinanceReconcile)
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	var in struct {
		Classification  string `json:"classification"`
		Reason          string `json:"reason"`
		ExpectedVersion int64  `json:"expected_version"`
	}
	if !financeDecode(w, r, &in) {
		financeError(w, domain.ErrInvalidInput)
		return
	}
	ctx, cancel := timeoutCtx(r)
	defer cancel()
	version, err := h.finance.SetTenantClassification(ctx, a, chi.URLParam(r, "id"), in.Classification, in.Reason, in.ExpectedVersion)
	if err != nil {
		financeError(w, err)
		return
	}
	admincommand.Reply(w, http.StatusOK, map[string]any{"tenant_id": chi.URLParam(r, "id"), "classification": in.Classification, "version": version})
}
