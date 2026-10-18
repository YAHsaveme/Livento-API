package accountstate

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/admincommand"
	"github.com/livento/livento/pkg/middleware"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTask3AccountStatePostgresOwnerCASReplayAudit(t *testing.T) {
	raw := os.Getenv("LIVENTO_028_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("BLOCKED_BY_HOST: mandatory auth owner state/audit PostgreSQL proof")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/livento_028_verify" {
		t.Fatal("isolated loopback database required")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, raw)
	if err != nil {
		t.Fatal("invalid database configuration")
	}
	defer db.Close()
	id := uuid.NewString()
	var stamp time.Time
	if err := db.QueryRow(ctx, `INSERT INTO users(id,email,password_hash) VALUES($1,$2,'UNCHANGED_FIXTURE') RETURNING updated_at`, id, id+"@invalid.test").Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	active := false
	in := AccountStateChange{Active: &active, ExpectedUpdatedAt: &stamp, Purpose: "account_security"}
	a := admincommand.Actor{Subject: uuid.NewString(), Session: uuid.NewString()}
	key := uuid.NewString()
	uc := NewAccountState(Postgres{db})
	first, err := uc.Change(ctx, a, id, key, in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := uc.Change(ctx, a, id, key, in)
	if err != nil {
		t.Fatal(err)
	}
	var one, two Result
	if json.Unmarshal(first, &one) != nil || json.Unmarshal(again, &two) != nil || one.Active || two.Active || !one.UpdatedAt.Equal(two.UpdatedAt) {
		t.Fatal("suspend replay changed result")
	}
	if _, err := uc.Change(ctx, a, id, uuid.NewString(), in); !errors.Is(err, admincommand.ErrConflict) {
		t.Fatal("stale account state precondition accepted")
	}
	active = true
	in.ExpectedUpdatedAt = &one.UpdatedAt
	if _, err := uc.Change(ctx, a, id, uuid.NewString(), in); err != nil {
		t.Fatal(err)
	}
	var state bool
	var credential string
	var count int
	if err := db.QueryRow(ctx, `SELECT is_active,password_hash FROM users WHERE id=$1`, id).Scan(&state, &credential); err != nil || !state || credential != "UNCHANGED_FIXTURE" {
		t.Fatal("account mutation changed credential or failed reactivate")
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM customer_management_commands WHERE operator_subject_id=$1`, a.Subject).Scan(&count); err != nil || count != 2 {
		t.Fatal("state commands missing atomic audit or duplicated on retry")
	}
	// Exercise the registered HTTP route with both authentication layers and a
	// real durable session, checking that rejected service credentials do not mutate.
	jwtSecret, internalSecret := strings.Repeat("a", 40), strings.Repeat("i", 40)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_JWT_SECRET", jwtSecret)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_SUBJECTS", a.Subject)
	t.Setenv("LIVENTO_PLATFORM_ADMIN_USER_MANAGE_SUBJECTS", a.Subject)
	t.Setenv("LIVENTO_INTERNAL_SERVICE_SECRET", internalSecret)
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := db.Exec(ctx, `INSERT INTO platform_admin_sessions(jti,subject_id,issued_at,expires_at) VALUES($1,$2,$3,$4)`, a.Session, a.Subject, now, now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT updated_at FROM users WHERE id=$1`, id).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	claims := middleware.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: a.Subject, ID: a.Session, Issuer: "livento-platform-admin", Audience: jwt.ClaimStrings{"livento-platform-admin-api"}, IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(5 * time.Minute))}, UserID: a.Subject, Role: "platform_admin", TokenType: "platform_admin"}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(jwtSecret))
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	Register(router, db)
	active = false
	in.ExpectedUpdatedAt = &stamp
	payload, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	httpKey := uuid.NewString()
	for _, provided := range []string{"", "wrong", internalSecret} {
		r := httptest.NewRequest("POST", "/internal/v1/admin/users/"+id+"/state", strings.NewReader(string(payload)))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Idempotency-Key", httpKey)
		r.Header.Set("X-Livento-Internal-Secret", provided)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		want := 401
		if provided == internalSecret {
			want = 200
		}
		if w.Code != want {
			t.Fatalf("owner HTTP status=%d want=%d", w.Code, want)
		}
		if err := db.QueryRow(ctx, `SELECT is_active FROM users WHERE id=$1`, id).Scan(&state); err != nil || state != (provided != internalSecret) {
			t.Fatal("owner HTTP service-secret mutation boundary failed")
		}
	}
}
