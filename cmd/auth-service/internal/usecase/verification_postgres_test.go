package usecase

import (
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/livento/livento/cmd/auth-service/internal/repository"
	"github.com/livento/livento/pkg/config"
)

func TestCompletionIssuerRequiresConsentAndVerificationClaims(t *testing.T) {
	dsn := os.Getenv("LIVENTO_COMPLETION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated completion DB required")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "5432" || (parsed.Path != "/completion_test" && parsed.Path != "/livento_completion_verify") {
		t.Fatal("isolated completion database required")
	}
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tokens := newFakeAuthRepo()
	u := NewAuthUsecase(repository.NewPostgresAuthRepo(db), tokens, config.JWTConfig{Secret: "fixture-signing-key", AccessTTL: time.Minute, RefreshTTL: time.Hour}, nil, nil).(*authUsecase)
	u.async = func(func()) {} // no SMTP, no detached work in this proof
	req := &domain.RegisterRequest{Email: uuid.NewString() + "@invalid.test", Password: "Fixture-Password-2026!", FullName: "Fixture"}
	if _, err = u.Register(t.Context(), req); !errors.Is(err, ErrLegalConsent) {
		t.Fatalf("register without consent: %v", err)
	}
	req.LegalVersion = CurrentLegalVersion
	user, err := u.Register(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := u.Login(t.Context(), &domain.AuthRequest{Email: user.Email, Password: req.Password})
	if err != nil {
		t.Fatal(err)
	}
	readClaims := func(raw string) (jwt.MapClaims, error) {
		token, err := jwt.Parse(raw, func(*jwt.Token) (any, error) { return []byte(u.cfg.Secret), nil }, jwt.WithValidMethods([]string{"HS256"}))
		if err != nil {
			return nil, err
		}
		return token.Claims.(jwt.MapClaims), nil
	}
	claims, err := readClaims(pair.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if claims["email_verified"] != false || claims["legal_version"] != CurrentLegalVersion {
		t.Fatalf("unverified issuer claims wrong: %v", claims["email_verified"])
	}
	hash := hashOTP(u.cfg.Secret, "verify-email:"+user.ID+":"+user.Email, "123456")
	if _, err = u.security.IssueVerification(t.Context(), user.ID, user.Email, hash); err != nil {
		t.Fatal(err)
	}
	verified, err := u.VerifyEmail(t.Context(), pair.AccessToken, "123456")
	if err != nil {
		t.Fatal(err)
	}
	claims, err = readClaims(verified.AccessToken)
	if err != nil || claims["email_verified"] != true {
		t.Fatalf("verified issuer: %v", err)
	}
	if _, err = u.VerifyEmail(t.Context(), pair.AccessToken, "123456"); !errors.Is(err, ErrVerificationCode) {
		t.Fatalf("replay must fail: %v", err)
	}
	if _, err = u.ExportAccount(t.Context(), verified.AccessToken); err != nil {
		t.Fatal(err)
	}
}
