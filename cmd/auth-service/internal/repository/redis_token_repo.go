package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/livento/livento/cmd/auth-service/internal/domain"
	"github.com/redis/go-redis/v9"
)

type redisTokenRepo struct {
	client *redis.Client
}

// NewRedisTokenRepo creates a new Redis-backed token repository.
func NewRedisTokenRepo(client *redis.Client) domain.TokenRepository {
	return &redisTokenRepo{client: client}
}

func (r *redisTokenRepo) StoreRefreshToken(ctx context.Context, tokenID string, userID string, expiresAt time.Time) error {
	key := fmt.Sprintf("refresh_token:%s", tokenID)
	ttl := time.Until(expiresAt)
	if ttl <= 0 {
		return nil // Already expired
	}

	// We store the userID as the value. If the key exists, the token is valid.
	return r.client.Set(ctx, key, userID, ttl).Err()
}

func (r *redisTokenRepo) RevokeRefreshToken(ctx context.Context, tokenID string) error {
	key := fmt.Sprintf("refresh_token:%s", tokenID)
	deleted, err := r.client.Del(ctx, key).Result()
	if err != nil {
		return err
	}
	if deleted == 0 {
		return errors.New("token already revoked")
	}
	return nil
}

func (r *redisTokenRepo) IsRefreshTokenRevoked(ctx context.Context, tokenID string) (bool, error) {
	key := fmt.Sprintf("refresh_token:%s", tokenID)

	// If the key does not exist, we consider it revoked (or expired)
	exists, err := r.client.Exists(ctx, key).Result()
	if err != nil {
		return false, err
	}

	return exists == 0, nil
}

func (r *redisTokenRepo) StoreOTP(ctx context.Context, email string, otp string, expiresAt time.Time) error {
	key := fmt.Sprintf("otp:%s", email)
	ttl := time.Until(expiresAt)
	if ttl <= 0 {
		return nil
	}
	return r.client.Set(ctx, key, otp, ttl).Err()
}

func (r *redisTokenRepo) GetOTP(ctx context.Context, email string) (string, error) {
	key := fmt.Sprintf("otp:%s", email)
	otp, err := r.client.Get(ctx, key).Result()
	if err != nil {
		if err == redis.Nil {
			return "", nil
		}
		return "", err
	}
	return otp, nil
}

func (r *redisTokenRepo) DeleteOTP(ctx context.Context, email string) error {
	key := fmt.Sprintf("otp:%s", email)
	return r.client.Del(ctx, key).Err()
}
