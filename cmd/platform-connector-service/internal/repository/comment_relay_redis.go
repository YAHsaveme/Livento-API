package repository

import (
	"context"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/redis/go-redis/v9"
)

var commentRelayRateLimitScript = redis.NewScript(`
local current = redis.call('INCR', KEYS[1])
if current == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return current
`)

type redisCommentRelayRateLimiter struct {
	client *redis.Client
}

func NewRedisCommentRelayRateLimiter(client *redis.Client) domain.CommentRelayRateLimiter {
	return &redisCommentRelayRateLimiter{client: client}
}

func (r *redisCommentRelayRateLimiter) Allow(
	ctx context.Context,
	key string,
	limit int,
	window time.Duration,
) (bool, error) {
	count, err := commentRelayRateLimitScript.Run(
		ctx,
		r.client,
		[]string{"comment-relay:rate:" + key},
		window.Milliseconds(),
	).Int64()
	if err != nil {
		return false, err
	}
	return count <= int64(limit), nil
}
