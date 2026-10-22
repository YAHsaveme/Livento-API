package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"
)

func loginAttemptKey(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return "auth:login-attempts:" + hex.EncodeToString(sum[:])
}
func (r *redisTokenRepo) LoginBlocked(ctx context.Context, email string) (bool, error) {
	s, err := r.client.Get(ctx, loginAttemptKey(email)).Result()
	if err == redis.Nil {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	n, err := strconv.Atoi(s)
	return n >= 5, err
}

var loginFailedScript = redis.NewScript(`local n=redis.call('INCR',KEYS[1]);if n==1 then redis.call('EXPIRE',KEYS[1],900) end;return n`)

func (r *redisTokenRepo) LoginFailed(ctx context.Context, email string) error {
	return loginFailedScript.Run(ctx, r.client, []string{loginAttemptKey(email)}).Err()
}
func (r *redisTokenRepo) LoginSucceeded(ctx context.Context, email string) error {
	return r.client.Del(ctx, loginAttemptKey(email)).Err()
}
