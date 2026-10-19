package accountstate

import (
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/middleware"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTask3AccountStateOwnerRequiresAdminSession(t *testing.T) {
	r := chi.NewRouter()
	Register(r, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/internal/v1/admin/users/cccccccc-cccc-4ccc-8ccc-cccccccccccc/state", nil))
	if w.Code != 401 {
		t.Fatalf("owner auth boundary got %d want 401", w.Code)
	}
}

func TestTask3ReviewAccountStateInternalSecretBeforeOperatorAndData(t *testing.T) {
	secret, jwtSecret := strings.Repeat("i", 40), strings.Repeat("a", 40)
	id, jti := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	t.Setenv("LIVENTO_INTERNAL_SERVICE_SECRET", secret)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_JWT_SECRET", jwtSecret)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_SUBJECTS", id)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_USER_MANAGE_SUBJECTS", id)
	now := time.Now().UTC().Truncate(time.Second)
	claims := middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: id, ID: jti, Issuer: "livento-platform-admin", Audience: jwt.ClaimStrings{"livento-platform-admin-api"}, IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute))}, UserID: id, Role: "platform_admin", TokenType: "platform_admin"}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(jwtSecret))
	if err != nil {
		t.Fatal(err)
	}
	for _, provided := range []string{"", "wrong", secret} {
		router := chi.NewRouter()
		Register(router, nil)
		r := httptest.NewRequest("POST", "/internal/v1/admin/users/cccccccc-cccc-4ccc-8ccc-cccccccccccc/state", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Livento-Internal-Secret", provided)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		want := 401
		if provided == secret {
			want = 503
		} // Correct secret proceeds to the absent durable-session store.
		if w.Code != want {
			t.Errorf("internal authentication: status=%d want=%d", w.Code, want)
		}
	}
}
