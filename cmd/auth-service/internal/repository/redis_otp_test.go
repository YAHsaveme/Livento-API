package repository

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newOTPRepo(t *testing.T) (*redisTokenRepo, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	return NewRedisTokenRepo(redis.NewClient(&redis.Options{Addr: server.Addr()})).(*redisTokenRepo), server
}

func TestConsumeOTPWorksOnceAndCountsWrongGuesses(t *testing.T) {
	ctx := context.Background()
	repo, server := newOTPRepo(t)
	if err := repo.StoreOTP(ctx, "a@example.com", "hash", time.Now().Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if ok, _ := repo.ConsumeOTP(ctx, "a@example.com", "wrong", 3); ok {
		t.Fatal("a wrong hash must not match")
	}
	if ok, err := repo.ConsumeOTP(ctx, "a@example.com", "hash", 3); err != nil || !ok {
		t.Fatalf("the right hash matches once: %v %v", ok, err)
	}
	if ok, _ := repo.ConsumeOTP(ctx, "a@example.com", "hash", 3); ok {
		t.Fatal("a consumed OTP must not match again")
	}
	if server.Exists("otp_attempts:a@example.com") {
		t.Fatal("the attempt counter goes with the OTP")
	}
}

func TestConsumeOTPDeletesTheCodeAfterTooManyWrongGuesses(t *testing.T) {
	ctx := context.Background()
	repo, server := newOTPRepo(t)
	_ = repo.StoreOTP(ctx, "a@example.com", "hash", time.Now().Add(5*time.Minute))
	for i := 0; i < 3; i++ {
		if ok, _ := repo.ConsumeOTP(ctx, "a@example.com", "wrong", 3); ok {
			t.Fatal("wrong hash matched")
		}
	}
	if server.Exists("otp:a@example.com") {
		t.Fatal("the OTP must be gone after the limit")
	}
	if ok, _ := repo.ConsumeOTP(ctx, "a@example.com", "hash", 3); ok {
		t.Fatal("the right code after the limit must not work")
	}
	// a new OTP starts a new count
	_ = repo.StoreOTP(ctx, "a@example.com", "hash2", time.Now().Add(5*time.Minute))
	if ok, _ := repo.ConsumeOTP(ctx, "a@example.com", "hash2", 3); !ok {
		t.Fatal("a freshly stored OTP must work")
	}
}

func TestConsumeOTPIsAtomicUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	repo, _ := newOTPRepo(t)
	_ = repo.StoreOTP(ctx, "a@example.com", "hash", time.Now().Add(5*time.Minute))
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := repo.ConsumeOTP(ctx, "a@example.com", "hash", 100); ok {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("exactly one concurrent request may use the OTP, got %d", wins.Load())
	}
}

func TestTokensValidAfterRoundTrip(t *testing.T) {
	ctx := context.Background()
	repo, _ := newOTPRepo(t)
	if got, err := repo.TokensValidAfter(ctx, "u1"); err != nil || !got.IsZero() {
		t.Fatalf("unset must be the zero time: %v %v", got, err)
	}
	at := time.UnixMilli(time.Now().UnixMilli())
	if err := repo.SetTokensValidAfter(ctx, "u1", at, time.Hour); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.TokensValidAfter(ctx, "u1"); !got.Equal(at) {
		t.Fatalf("round trip: %v != %v", got, at)
	}
}

func TestTokensValidAfterNeverMovesBackwards(t *testing.T) {
	ctx := context.Background()
	repo, _ := newOTPRepo(t)
	later := time.UnixMilli(2_000_000)
	_ = repo.SetTokensValidAfter(ctx, "u1", later, time.Hour)
	_ = repo.SetTokensValidAfter(ctx, "u1", later.Add(-5*time.Second), time.Hour)
	if got, _ := repo.TokensValidAfter(ctx, "u1"); !got.Equal(later) {
		t.Fatalf("a slower, older request lowered the cutoff: %v", got)
	}
	_ = repo.SetTokensValidAfter(ctx, "u1", later.Add(time.Second), time.Hour)
	if got, _ := repo.TokensValidAfter(ctx, "u1"); !got.Equal(later.Add(time.Second)) {
		t.Fatalf("a newer cutoff must replace it: %v", got)
	}
}
