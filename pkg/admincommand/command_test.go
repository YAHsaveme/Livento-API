package admincommand

import (
	"context"
	"errors"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/middleware"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const actorID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
const sessionID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

func TestTask3OwnerAuthorizationRechecksScopeAndDurableSession(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	cfg := Config{Secret: strings.Repeat("k", 40), Subjects: map[string]bool{actorID: true}, Grants: map[string]bool{actorID: true}}
	claims := middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: actorID, ID: sessionID, Issuer: "livento-platform-admin", Audience: jwt.ClaimStrings{"livento-platform-admin-api"}, IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(10 * time.Minute))}, UserID: actorID, Role: "platform_admin", TokenType: "platform_admin"}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(cfg.Secret))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []string{"allowed", "no_grant", "revoked", "store_error", "missing_store", "merchant", "jwt_permissions"} {
		t.Run(tc, func(t *testing.T) {
			c := cfg
			read := func(context.Context, string, string, time.Time) (bool, error) { return true, nil }
			want := 0
			token := raw
			switch tc {
			case "no_grant":
				c.Grants = nil
				want = 403
			case "revoked":
				read = func(context.Context, string, string, time.Time) (bool, error) { return false, nil }
				want = 401
			case "store_error":
				read = func(context.Context, string, string, time.Time) (bool, error) { return false, errors.New("private") }
				want = 503
			case "missing_store":
				read = nil
				want = 503
			case "merchant", "jwt_permissions":
				cl := claims
				if tc == "merchant" {
					cl.TokenType = "access"
				} else {
					cl.Permissions = []string{"admin.users.manage"}
				}
				token, _ = jwt.NewWithClaims(jwt.SigningMethodHS256, cl).SignedString([]byte(c.Secret))
				want = 403
			}
			r := httptest.NewRequest("POST", "http://owner/internal", nil)
			r.Header.Set("Authorization", "Bearer "+token)
			_, status := Authorize(r, c, read, now)
			if status != want {
				t.Fatalf("got %d want %d", status, want)
			}
		})
	}
}

func TestTask3CommandInputIsBounded(t *testing.T) {
	for _, body := range []string{`{"purpose":"classification_review","email":"private@example.test"}`, `{} {}`, strings.Repeat("x", 5000)} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		var in struct {
			Purpose string `json:"purpose"`
		}
		if Decode(w, r, &in) == nil {
			t.Fatal("unsafe input accepted")
		}
	}
}
