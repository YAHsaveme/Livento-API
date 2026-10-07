package usecase

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
)

func TestDisabledUserRefreshDeniesPairAndConsumesOldToken(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newTestAuthUsecase(repo)
	ctx := context.Background()
	user, err := uc.Register(ctx, &domain.RegisterRequest{Email: "disabled@example.test", Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := uc.Login(ctx, &domain.AuthRequest{Email: user.Email, Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	oldID := parseJWT(t, tokens.RefreshToken)["jti"].(string)
	user.IsActive = false
	pair, err := uc.Refresh(ctx, tokens.RefreshToken)
	if !errors.Is(err, ErrAccountDisabled) || pair != nil {
		t.Fatalf("disabled refresh returned pair=%v error=%v", pair != nil, err)
	}
	if len(repo.refreshTokens) != 1 || !repo.refreshTokens[oldID].revoked {
		t.Fatal("disabled refresh issued a token or preserved the consumed token")
	}
	user.IsActive = true
	if pair, err := uc.Refresh(ctx, tokens.RefreshToken); !errors.Is(err, ErrTokenRevoked) || pair != nil {
		t.Fatalf("old token revived after re-enable: %v", err)
	}
}

func TestTokenGenerationBoundaryRejectsDisabledUser(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := NewAuthUsecase(repo, repo, testJWTConfig(), nil, &fakeMailer{}).(*authUsecase)
	pair, err := uc.generateTokenPair(context.Background(), &domain.User{ID: "disabled", IsActive: false})
	if !errors.Is(err, ErrAccountDisabled) || pair != nil || len(repo.refreshTokens) != 0 {
		t.Fatalf("token generation bypassed active guard: %v", err)
	}
}

type serializedTokenRepo struct {
	*fakeAuthRepo
	mu sync.Mutex
}

func (r *serializedTokenRepo) StoreRefreshToken(ctx context.Context, id, userID string, expires time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeAuthRepo.StoreRefreshToken(ctx, id, userID, expires)
}

func (r *serializedTokenRepo) RevokeRefreshToken(ctx context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeAuthRepo.RevokeRefreshToken(ctx, id)
}

func TestConcurrentRefreshCannotReviveDisabledUser(t *testing.T) {
	repo := newFakeAuthRepo()
	tokenRepo := &serializedTokenRepo{fakeAuthRepo: repo}
	uc := NewAuthUsecase(repo, tokenRepo, testJWTConfig(), nil, &fakeMailer{})
	ctx := context.Background()
	user, err := uc.Register(ctx, &domain.RegisterRequest{Email: "disabled-concurrent@example.test", Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := uc.Login(ctx, &domain.AuthRequest{Email: user.Email, Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	user.IsActive = false
	gate := make(chan struct{})
	results := make(chan error, 8)
	for range 8 {
		go func() {
			<-gate
			pair, err := uc.Refresh(ctx, tokens.RefreshToken)
			if pair != nil {
				err = fmt.Errorf("disabled account received a token pair")
			}
			results <- err
		}()
	}
	close(gate)
	disabled := 0
	for range 8 {
		err := <-results
		switch {
		case errors.Is(err, ErrAccountDisabled):
			disabled++
		case errors.Is(err, ErrTokenRevoked):
		default:
			t.Fatalf("unexpected concurrent refresh result: %v", err)
		}
	}
	if disabled != 1 || len(repo.refreshTokens) != 1 {
		t.Fatalf("disabled=%d token records=%d", disabled, len(repo.refreshTokens))
	}
}
