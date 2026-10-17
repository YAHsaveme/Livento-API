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

func otpKey(email string) string         { return fmt.Sprintf("otp:%s", email) }
func otpAttemptsKey(email string) string { return fmt.Sprintf("otp_attempts:%s", email) }

func (r *redisTokenRepo) StoreOTP(ctx context.Context, email string, otp string, expiresAt time.Time) error {
	ttl := time.Until(expiresAt)
	if ttl <= 0 {
		return nil
	}
	pipe := r.client.TxPipeline()
	pipe.Set(ctx, otpKey(email), otp, ttl)
	pipe.Del(ctx, otpAttemptsKey(email))
	_, err := pipe.Exec(ctx)
	return err
}

// consumeOTPScript compares and deletes in one step, so one OTP can never be used twice by concurrent requests,
// and counts wrong guesses for the lifetime of the OTP.
var consumeOTPScript = redis.NewScript(`
local stored = redis.call('GET', KEYS[1])
if not stored then return 0 end
if stored == ARGV[1] then
  redis.call('DEL', KEYS[1], KEYS[2])
  return 1
end
local n = redis.call('INCR', KEYS[2])
if n == 1 then redis.call('PEXPIRE', KEYS[2], redis.call('PTTL', KEYS[1])) end
if n >= tonumber(ARGV[2]) then redis.call('DEL', KEYS[1], KEYS[2]) end
return 0
`)

func (r *redisTokenRepo) ConsumeOTP(ctx context.Context, email string, otpHash string, maxAttempts int) (bool, error) {
	n, err := consumeOTPScript.Run(ctx, r.client, []string{otpKey(email), otpAttemptsKey(email)}, otpHash, maxAttempts).Int()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

func tokensValidAfterKey(userID string) string { return fmt.Sprintf("tokens_valid_after:%s", userID) }

func (r *redisTokenRepo) SetTokensValidAfter(ctx context.Context, userID string, after time.Time, ttl time.Duration) error {
	return r.client.Set(ctx, tokensValidAfterKey(userID), after.UnixMilli(), ttl).Err()
}

func (r *redisTokenRepo) TokensValidAfter(ctx context.Context, userID string) (time.Time, error) {
	ms, err := r.client.Get(ctx, tokensValidAfterKey(userID)).Int64()
	if err != nil {
		if err == redis.Nil {
			return time.Time{}, nil
		}
		return time.Time{}, err
	}
	return time.UnixMilli(ms), nil
}
