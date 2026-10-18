package accountstate

import (
	"context"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/admincommand"
	"net/http"
	"time"
)

func Register(r chi.Router, db *pgxpool.Pool) {
	r.With(admincommand.RequireInternal).Post("/internal/v1/admin/users/{id}/state", func(w http.ResponseWriter, r *http.Request) {
		var check admincommand.SessionCheck
		if db != nil {
			check = admincommand.CheckSession(db)
		}
		a, status := admincommand.Authorize(r, admincommand.FromEnv("LIVENTO_PLATFORM_ADMIN_USER_MANAGE_SUBJECTS"), check, time.Now().UTC())
		if status != 0 {
			admincommand.Reply(w, status, map[string]string{"code": "OWNER_FORBIDDEN"})
			return
		}
		var in AccountStateChange
		if admincommand.Decode(w, r, &in) != nil {
			admincommand.Error(w, admincommand.ErrInvalid)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		out, err := NewAccountState(Postgres{db}).Change(ctx, a, chi.URLParam(r, "id"), r.Header.Get("Idempotency-Key"), in)
		if err != nil {
			admincommand.Error(w, err)
			return
		}
		admincommand.Reply(w, 200, out)
	})
}
