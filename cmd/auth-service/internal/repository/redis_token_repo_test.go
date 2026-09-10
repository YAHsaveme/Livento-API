package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRedisTokenRepoStoresRefreshTokenUntilExpiry(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	repo := NewRedisTokenRepo(client)

	if err := repo.StoreRefreshToken(ctx, "token-1", "user-1", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("StoreRefreshToken() error = %v", err)
	}

	revoked, err := repo.IsRefreshTokenRevoked(ctx, "token-1")
	if err != nil {
		t.Fatalf("IsRefreshTokenRevoked() error = %v", err)
	}
	if revoked {
		t.Fatal("stored refresh token should be valid")
	}

	value, err := server.Get("refresh_token:token-1")
	if err != nil {
		t.Fatalf("redis value error = %v", err)
	}
	if value != "user-1" {
		t.Fatalf("redis value = %q, want user-1", value)
	}
	if ttl := server.TTL("refresh_token:token-1"); ttl <= 0 {
		t.Fatalf("redis ttl = %s, want positive ttl", ttl)
	}
}

func TestRedisTokenRepoRevokesMissingAndExpiredTokens(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	repo := NewRedisTokenRepo(client)

	if revoked, err := repo.IsRefreshTokenRevoked(ctx, "missing"); err != nil || !revoked {
		t.Fatalf("missing token revoked = %v, err = %v; want revoked without error", revoked, err)
	}

	if err := repo.StoreRefreshToken(ctx, "token-1", "user-1", time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("StoreRefreshToken() error = %v", err)
	}
	if err := repo.RevokeRefreshToken(ctx, "token-1"); err != nil {
		t.Fatalf("RevokeRefreshToken() error = %v", err)
	}
	if revoked, err := repo.IsRefreshTokenRevoked(ctx, "token-1"); err != nil || !revoked {
		t.Fatalf("revoked token revoked = %v, err = %v; want revoked without error", revoked, err)
	}

	if err := repo.StoreRefreshToken(ctx, "expired", "user-1", time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("StoreRefreshToken() expired error = %v", err)
	}
	if server.Exists("refresh_token:expired") {
		t.Fatal("expired token should not be stored")
	}
}
