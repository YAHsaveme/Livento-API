// Package admincommand contains shared command transport guards, not customer
// or account state. Each owning service supplies its own transaction/usecase.
package admincommand

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/pkg/middleware"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type Actor struct{ Subject, Session string }
type Config struct {
	Secret           string
	Subjects, Grants map[string]bool
}
type SessionCheck func(context.Context, string, string, time.Time) (bool, error)

// RequireInternal is the service-secret layer before operator token/session
// validation. Match the existing owner header trimming and constant-time check.
func RequireInternal(next http.Handler) http.Handler {
	secret := strings.TrimSpace(os.Getenv("LIVENTO_INTERNAL_SERVICE_SECRET"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := strings.TrimSpace(r.Header.Get("X-Livento-Internal-Secret"))
		if secret == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(secret)) != 1 {
			Reply(w, http.StatusUnauthorized, map[string]string{"code": "OWNER_FORBIDDEN"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func ValidID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}
func SubjectSet(raw string) map[string]bool {
	out := map[string]bool{}
	for _, s := range strings.Split(raw, ",") {
		s = strings.TrimSpace(s)
		if ValidID(s) {
			out[s] = true
		}
	}
	return out
}
func FromEnv(grantEnv string) Config {
	return Config{Secret: os.Getenv("LIVENTO_PLATFORM_ADMIN_JWT_SECRET"), Subjects: SubjectSet(os.Getenv("LIVENTO_PLATFORM_ADMIN_SUBJECTS")), Grants: SubjectSet(os.Getenv(grantEnv))}
}
func Authorize(r *http.Request, c Config, check SessionCheck, now time.Time) (Actor, int) {
	header := r.Header.Get("Authorization")
	if len(c.Secret) < 32 || !strings.HasPrefix(header, "Bearer ") || len(header) > 8192 {
		return Actor{}, 401
	}
	claims := &middleware.Claims{}
	token, err := jwt.ParseWithClaims(strings.TrimPrefix(header, "Bearer "), claims, func(*jwt.Token) (any, error) { return []byte(c.Secret), nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer("livento-platform-admin"), jwt.WithAudience("livento-platform-admin-api"), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithTimeFunc(func() time.Time { return now }))
	if err != nil || !token.Valid {
		return Actor{}, 401
	}
	if !ValidID(claims.Subject) || !ValidID(claims.ID) || !c.Subjects[claims.Subject] || !c.Grants[claims.Subject] || claims.UserID != claims.Subject || claims.Role != "platform_admin" || claims.TokenType != "platform_admin" || claims.IssuedAt == nil || claims.NotBefore == nil || claims.ExpiresAt == nil || claims.ExpiresAt.Time.Sub(claims.IssuedAt.Time) > 15*time.Minute || !claims.ExpiresAt.After(claims.IssuedAt.Time) || claims.TenantID != "" || claims.WorkspaceID != "" || len(claims.TenantIDs) > 0 || len(claims.WorkspaceIDs) > 0 || len(claims.TenantRoles) > 0 || len(claims.Permissions) > 0 || len(claims.Audience) != 1 {
		return Actor{}, 403
	}
	if check == nil {
		return Actor{}, 503
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	active, err := check(ctx, claims.ID, claims.Subject, now)
	if err != nil {
		return Actor{}, 503
	}
	if !active {
		return Actor{}, 401
	}
	return Actor{Subject: claims.Subject, Session: claims.ID}, 0
}
func Decode(w http.ResponseWriter, r *http.Request, out any) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return ErrInvalid
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return ErrInvalid
	}
	return nil
}

var ErrInvalid = errors.New("invalid command")
var ErrConflict = errors.New("command precondition or idempotency conflict")
var ErrNotFound = errors.New("command target not found")

type RowReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func CheckSession(db RowReader) SessionCheck {
	return func(ctx context.Context, jti, subject string, now time.Time) (bool, error) {
		var ok bool
		err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.platform_admin_sessions WHERE jti=$1::uuid AND subject_id=$2::uuid AND revoked_at IS NULL AND issued_at<=$3 AND expires_at>$3)`, jti, subject, now).Scan(&ok)
		return ok, err
	}
}

func Reply(w http.ResponseWriter, status int, out any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}
func Error(w http.ResponseWriter, err error) {
	status := 503
	code := "OWNER_UNAVAILABLE"
	switch {
	case errors.Is(err, ErrInvalid):
		status, code = 400, "INVALID_COMMAND"
	case errors.Is(err, ErrConflict):
		status, code = 409, "COMMAND_CONFLICT"
	case errors.Is(err, ErrNotFound):
		status, code = 404, "TARGET_NOT_FOUND"
	}
	Reply(w, status, map[string]string{"code": code})
}
