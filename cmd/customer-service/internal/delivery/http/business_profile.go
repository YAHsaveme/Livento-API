package httpdelivery

import (
	"context"
	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/admincommand"
	"net/http"
	"time"
)

func (h *Handler) changeBusinessProfile(w http.ResponseWriter, r *http.Request) {
	cfg := admincommand.FromEnv("LIVENTO_PLATFORM_ADMIN_PROFILE_MANAGE_SUBJECTS")
	var check admincommand.SessionCheck
	if h.usecase != nil {
		check = h.usecase.BusinessProfileSessionCheck()
	}
	a, status := admincommand.Authorize(r, cfg, check, time.Now().UTC())
	if status != 0 {
		admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var in domain.BusinessProfileChange
	if admincommand.Decode(w, r, &in) != nil {
		admincommand.Error(w, admincommand.ErrInvalid)
		return
	}
	profiles := h.usecase.BusinessProfiles()
	if profiles == nil {
		admincommand.Error(w, context.Canceled)
		return
	}
	out, err := profiles.Change(ctx, a, chi.URLParam(r, "tenantID"), r.Header.Get("Idempotency-Key"), in)
	if err != nil {
		admincommand.Error(w, err)
		return
	}
	admincommand.Reply(w, 200, out)
}
