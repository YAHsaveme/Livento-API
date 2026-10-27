package main

// The operator login password can be changed from the administrator page. The bcrypt hash is stored in one database row
// (migration 000092); while that row is absent the environment hash keeps working, so deleting the row is the rollback.
// Changing it needs the current password, goes through the same global attempt limiter as login, and is audited before
// anything is written. Tokens that were already issued live at most 15 minutes and are not revoked.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	passwordPath      = adminPrefix + "password"
	passwordRoute     = "password-commands"
	minPasswordBytes  = 10
	passwordBodyLimit = 2 << 10
)

var errCredentialConflict = errors.New("operator credential changed concurrently")

// credentialStore keeps the operator password hash. version 0 means "no stored row yet".
type credentialStore interface {
	LoadCredential(ctx context.Context) (hash string, version int64, found bool, err error)
	SaveCredential(ctx context.Context, hash string, expectedVersion int64, operator string) error
}

func (r *pgRepository) LoadCredential(ctx context.Context) (string, int64, bool, error) {
	if r.credentials == nil {
		return "", 0, false, errors.New("credential store unavailable")
	}
	var hash string
	var version int64
	err := r.credentials.QueryRow(ctx, `SELECT password_bcrypt, version FROM public.platform_admin_login_credential WHERE id = 1`).Scan(&hash, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	return hash, version, err == nil, err
}

// SaveCredential writes the first row (expectedVersion 0) or replaces the current one only if nobody changed it meanwhile.
func (r *pgRepository) SaveCredential(ctx context.Context, hash string, expected int64, operator string) error {
	if r.credentials == nil {
		return errors.New("credential store unavailable")
	}
	var tag int64
	if expected == 0 {
		t, err := r.credentials.Exec(ctx, `INSERT INTO public.platform_admin_login_credential (id, password_bcrypt, version, updated_by) VALUES (1, $1, 1, $2) ON CONFLICT (id) DO NOTHING`, hash, operator)
		if err != nil {
			return err
		}
		tag = t.RowsAffected()
	} else {
		t, err := r.credentials.Exec(ctx, `UPDATE public.platform_admin_login_credential SET password_bcrypt = $1, version = version + 1, updated_by = $2, updated_at = now() WHERE id = 1 AND version = $3`, hash, operator, expected)
		if err != nil {
			return err
		}
		tag = t.RowsAffected()
	}
	if tag != 1 {
		return errCredentialConflict
	}
	return nil
}

func validateCredentialRole(ctx context.Context, p interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) error {
	var safe bool
	err := p.QueryRow(ctx, `WITH r AS (SELECT * FROM pg_roles WHERE rolname=current_user)
 SELECT NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)
 AND current_user=session_user
 AND pg_has_role(current_user,'platform_admin_credentials_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),'USAGE')
 AND NOT has_database_privilege(current_user,current_database(),'CREATE')
 AND NOT EXISTS (SELECT 1 FROM pg_namespace n WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'
  AND (has_schema_privilege(current_user,n.oid,'CREATE') OR n.nspowner=r.oid))
 AND has_table_privilege(current_user,'public.platform_admin_login_credential','SELECT')
 AND has_table_privilege(current_user,'public.platform_admin_login_credential','INSERT')
 AND has_table_privilege(current_user,'public.platform_admin_login_credential','UPDATE')
 AND NOT has_table_privilege(current_user,'public.platform_admin_login_credential','DELETE,TRUNCATE,REFERENCES,TRIGGER')
 AND NOT EXISTS (SELECT 1 FROM pg_roles x WHERE x.oid<>r.oid
  AND x.rolname<>'platform_admin_credentials_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)
  AND pg_has_role(current_user,x.oid,'MEMBER'))
 AND NOT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'
   AND c.relkind IN ('r','v','m','p','f','S') AND (
    c.relowner=r.oid
    OR (c.relkind<>'S' AND has_table_privilege(current_user,c.oid,'DELETE,TRUNCATE,REFERENCES,TRIGGER'))
    OR (c.relkind<>'S' AND NOT (n.nspname='public' AND c.relname='platform_admin_login_credential') AND has_any_column_privilege(current_user,c.oid,'SELECT,INSERT,UPDATE'))
    OR (c.relkind='S' AND has_sequence_privilege(current_user,c.oid,'USAGE,SELECT,UPDATE'))))
 AND NOT EXISTS (SELECT 1 FROM pg_proc f JOIN pg_namespace n ON n.oid=f.pronamespace
  WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'
   AND (f.proowner=r.oid OR (f.prosecdef AND has_function_privilege(current_user,f.oid,'EXECUTE')))) FROM r`).Scan(&safe)
	if err != nil || !safe {
		return errors.New("unsafe operator credential role")
	}
	return nil
}

func (h *handler) credentialStore() credentialStore {
	if !h.cfg.CredentialEnabled() {
		return nil
	}
	s, _ := h.repo.(credentialStore)
	return s
}

// activeLoginHash is the hash a login (or a password change) must match: the stored one when it exists, else the
// environment one. A store that cannot be read fails closed: falling back to the environment hash would let an
// old password work again while the database flaps.
func (h *handler) activeLoginHash(ctx context.Context) (hash []byte, version int64, err error) {
	store := h.credentialStore()
	if store == nil {
		return []byte(h.cfg.LoginHash), 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	stored, version, found, err := store.LoadCredential(ctx)
	if err != nil {
		return nil, 0, err
	}
	if !found {
		return []byte(h.cfg.LoginHash), 0, nil
	}
	return []byte(stored), version, nil
}

func validNewPassword(next, current, email string) bool {
	if !utf8.ValidString(next) || len(next) < minPasswordBytes || len(next) > 72 || next == current || strings.EqualFold(next, email) {
		return false
	}
	first, _ := utf8.DecodeRuneInString(next)
	return strings.Trim(next, string(first)) != "" // not one character repeated
}

type passwordChange struct {
	Current string `json:"current_password"`
	Next    string `json:"new_password"`
}

func (h *handler) changePassword(w http.ResponseWriter, r *http.Request, subject string) {
	store := h.credentialStore()
	if store == nil || h.cfg.LoginEmail == "" || r.Method != http.MethodPost || r.URL.RawQuery != "" {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: passwordRoute, Outcome: "invalid_request"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	// Only the operator the password belongs to may change it.
	if subject != h.cfg.LoginSubject {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: passwordRoute, Outcome: "denied"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 403, "PLATFORM_ADMIN_FORBIDDEN")
		return
	}
	// Guessing the current password through this route counts against the same per-minute budget as login.
	if !h.loginAllowed(h.now().UTC()) {
		if err := h.auditBounded(r.Context(), r, auditRecord{Subject: subject, Route: passwordRoute, Outcome: "rate_limited"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
		return
	}
	var in passwordChange
	decoded := decodeStrictLimit(w, r, &in, passwordBodyLimit)
	valid := decoded && len(in.Current) > 0 && len(in.Current) <= 72 && validNewPassword(in.Next, in.Current, h.cfg.LoginEmail)
	outcome := "allowed"
	if !valid {
		outcome = "invalid_request"
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: passwordRoute, Outcome: outcome}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if !valid {
		writeError(w, 400, "PASSWORD_INVALID")
		return
	}
	active, version, err := h.activeLoginHash(r.Context())
	if err != nil {
		writeError(w, 503, "PASSWORD_UNAVAILABLE")
		return
	}
	if bcrypt.CompareHashAndPassword(active, []byte(in.Current)) != nil {
		if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: passwordRoute, Outcome: "denied"}); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, 403, "PASSWORD_CURRENT_WRONG")
		return
	}
	cost, err := bcrypt.Cost(active)
	if err != nil || cost < bcrypt.DefaultCost {
		cost = bcrypt.DefaultCost
	}
	next, err := bcrypt.GenerateFromPassword([]byte(in.Next), cost)
	if err != nil {
		writeError(w, 503, "PASSWORD_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	switch err := store.SaveCredential(ctx, string(next), version, subject); {
	case errors.Is(err, errCredentialConflict):
		writeError(w, 409, "PASSWORD_CONFLICT")
	case err != nil:
		writeError(w, 503, "PASSWORD_UNAVAILABLE")
	default:
		h.loginSucceeded() // the correct current password gives its attempt slot back, like a login
		writeJSON(w, 200, map[string]bool{"changed": true})
	}
}
