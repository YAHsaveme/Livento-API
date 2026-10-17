package httpdelivery

import (
	"context"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/admincommand"
	"net/http"
	"time"
)

func (h *Handler) supportCaseCommand(w http.ResponseWriter, r *http.Request) {
	var check admincommand.SessionCheck
	if h.usecase != nil {
		check = h.usecase.BusinessProfileSessionCheck()
	}
	a, status := admincommand.Authorize(r, admincommand.FromEnv("LIVENTO_PLATFORM_ADMIN_SUPPORT_MANAGE_SUBJECTS"), check, time.Now().UTC())
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	var in domain.SupportCommand
	if admincommand.Decode(w, r, &in) != nil {
		admincommand.Error(w, admincommand.ErrInvalid)
		return
	}
	// Assignment accepts a configured support operator, never an arbitrary user
	// UUID supplied by the client. Clearing assignment remains a valid command.
	if in.Assignee != "" {
		grants := admincommand.FromEnv("LIVENTO_PLATFORM_ADMIN_SUPPORT_MANAGE_SUBJECTS")
		if !grants.Subjects[in.Assignee] || !grants.Grants[in.Assignee] {
			admincommand.Error(w, admincommand.ErrInvalid)
			return
		}
	}
	u := h.usecase.SupportCases()
	if u == nil {
		admincommand.Error(w, context.Canceled)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := u.Command(ctx, a, chi.URLParam(r, "caseID"), r.Header.Get("Idempotency-Key"), in)
	if errors.Is(err, domain.ErrForbidden) {
		admincommand.Reply(w, 403, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	if err != nil {
		admincommand.Error(w, err)
		return
	}
	// Keep the command response and Admin bridge bounded and text-free.
	admincommand.Reply(w, 200, struct {
		ID        string    `json:"id"`
		Version   int64     `json:"version"`
		Status    string    `json:"status"`
		UpdatedAt time.Time `json:"updated_at"`
	}{out.ID, out.Version, out.Status, out.UpdatedAt.UTC()})
}
