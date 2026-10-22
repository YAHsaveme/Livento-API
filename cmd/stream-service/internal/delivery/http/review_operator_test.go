package httpdelivery

import (
	"context"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type operatorUsecase struct {
	domain.StreamUsecase
	called string
}

func (u *operatorUsecase) StartSession(context.Context, string, string, string, domain.TransitionRequest) (*domain.StreamSession, error) {
	u.called = "start"
	return &domain.StreamSession{}, nil
}
func (u *operatorUsecase) GoLive(context.Context, string, string, string, domain.TransitionRequest) (*domain.StreamSession, error) {
	u.called = "go-live"
	return &domain.StreamSession{}, nil
}
func (u *operatorUsecase) RequestStopSession(context.Context, string, string, string, domain.TransitionRequest) (*domain.StreamSession, error) {
	u.called = "stop"
	return &domain.StreamSession{}, nil
}
func (u *operatorUsecase) EmergencyStop(context.Context, string, string, string, domain.EmergencyStopSessionRequest) (*domain.StreamSession, error) {
	u.called = "emergency-stop"
	return &domain.StreamSession{}, nil
}

func TestOperatorCanControlLive(t *testing.T) {
	for _, role := range []string{"owner", "admin", "operator", "viewer", "content", "moderator"} {
		for _, action := range []string{"start", "go-live", "stop", "emergency-stop"} {
			t.Run(role+"/"+action, func(t *testing.T) {
				uc := &operatorUsecase{}
				cfg := config.JWTConfig{Secret: "fixture"}
				r := chi.NewRouter()
				NewStreamHandler(uc, cfg).RegisterRoutes(r)
				token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}, TokenType: "access", UserID: "u", TenantIDs: []string{"t"}, TenantRoles: map[string]string{"t": role}}).SignedString([]byte(cfg.Secret))
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest("POST", "/workspaces/t/streams/s/"+action, strings.NewReader(`{}`))
				req.Header.Set("Authorization", "Bearer "+token)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				allowed := role == "owner" || role == "admin" || role == "operator"
				if allowed && uc.called != action {
					t.Fatalf("operator blocked: %d %s", w.Code, w.Body)
				}
				if !allowed && (uc.called != "" || w.Code != 403) {
					t.Fatalf("unauthorized action: %d", w.Code)
				}
			})
		}
	}
}
