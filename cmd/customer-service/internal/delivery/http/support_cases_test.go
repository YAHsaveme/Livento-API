package httpdelivery

import (
	"context"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestM4SupportOwnerRequiresInternalSecret(t *testing.T) {
	r := chi.NewRouter()
	NewHandler(nil, config.JWTConfig{}).RegisterRoutes(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/internal/v1/admin/support-cases/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa/commands", nil))
	if w.Code != 401 {
		t.Fatalf("support owner must authenticate before input/data: got %d want 401", w.Code)
	}
}

type supportOwnerProbe struct {
	domain.Repository
	sessions, commands int
	active             bool
	sessionErr         error
}

func (p *supportOwnerProbe) AdminSession(context.Context, string, string, time.Time) (bool, error) {
	p.sessions++
	return p.active, p.sessionErr
}
func (p *supportOwnerProbe) WithSupportTx(ctx context.Context, subject, key string, fn func(usecase.SupportTx) error) error {
	p.commands++
	if _, ok := ctx.Deadline(); !ok {
		panic("owner command must have deadline")
	}
	return errors.New("private provider payload")
}
func TestM4OwnerAuthDecodeAndAssignment(t *testing.T) {
	const subject = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const jti = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	secret, jwtSecret := strings.Repeat("i", 40), strings.Repeat("j", 40)
	t.Setenv("LIVENTO_INTERNAL_SERVICE_SECRET", secret)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_JWT_SECRET", jwtSecret)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_SUBJECTS", subject)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_SUPPORT_MANAGE_SUBJECTS", subject)
	now := time.Now().UTC().Truncate(time.Second)
	claims := middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: subject, ID: jti, Issuer: "livento-platform-admin", Audience: jwt.ClaimStrings{"livento-platform-admin-api"}, IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute))}, UserID: subject, Role: "platform_admin", TokenType: "platform_admin"}
	token, e := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(jwtSecret))
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []string{"internal", "token", "grant", "revoked", "session_error", "unknown", "trailing", "oversize", "query", "assignee", "valid"} {
		t.Run(tc, func(t *testing.T) {
			p := &supportOwnerProbe{active: true}
			body := `{"action":"priority","priority":"high","expected_version":1,"purpose":"support_request"}`
			path := "/internal/v1/admin/support-cases/" + subject + "/commands"
			want := 400
			switch tc {
			case "internal", "token", "revoked":
				want = 401
			case "grant":
				t.Setenv("LIVENTO_PLATFORM_ADMIN_SUPPORT_MANAGE_SUBJECTS", "")
				want = 403
			case "session_error":
				p.sessionErr = errors.New("private")
				want = 503
			case "unknown":
				body = strings.TrimSuffix(body, "}") + `,"email":"private@example.test"}`
			case "trailing":
				body += " {}"
			case "oversize":
				body = strings.Repeat("x", 5000)
			case "query":
				path += "?token=private"
			case "assignee":
				body = `{"action":"assign","assignee":"cccccccc-cccc-4ccc-8ccc-cccccccccccc","expected_version":1,"purpose":"support_request"}`
			case "valid":
				want = 503
			}
			if tc == "revoked" {
				p.active = false
			}
			router := chi.NewRouter()
			NewHandler(usecase.NewCustomerUsecase(p, nil, nil, nil, usecase.Config{}), config.JWTConfig{}).RegisterRoutes(router)
			r := httptest.NewRequest("POST", path, strings.NewReader(body))
			r.Header.Set("X-Livento-Internal-Secret", secret)
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("Idempotency-Key", jti)
			if tc == "internal" {
				r.Header.Set("X-Livento-Internal-Secret", "wrong")
			}
			if tc == "token" {
				r.Header.Set("Authorization", "Bearer invalid")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != want || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("status=%d want=%d body=%s", w.Code, want, w.Body.String())
			}
			if tc != "valid" && p.commands != 0 {
				t.Fatal("untrusted input reached mutation")
			}
			if tc == "valid" && p.commands != 1 {
				t.Fatal("authorized valid command did not reach owner")
			}
			if (tc == "internal" || tc == "token" || tc == "grant") && p.sessions != 0 {
				t.Fatal("authentication order violated")
			}
		})
	}
}
