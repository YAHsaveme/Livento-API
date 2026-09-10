package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const redisRateLimitScript = `
local count = redis.call('INCR', KEYS[1])
if count == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
local ttl = redis.call('PTTL', KEYS[1])
if ttl < 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
  ttl = tonumber(ARGV[1])
end
return {count, ttl}
`

type RateLimitDecision struct {
	Allowed    bool
	Limit      int64
	Remaining  int64
	RetryAfter time.Duration
}

type RateLimitStore interface {
	Take(ctx context.Context, identity string, limit int64, window time.Duration) (RateLimitDecision, error)
}

type redisRateLimitCommander interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd
}

type RedisRateLimitStore struct {
	client redisRateLimitCommander
	prefix string
}

func NewRedisRateLimitStore(client redisRateLimitCommander, prefix string) *RedisRateLimitStore {
	prefix = strings.Trim(strings.TrimSpace(prefix), ":")
	if prefix == "" {
		prefix = "livento:ratelimit"
	}
	return &RedisRateLimitStore{client: client, prefix: prefix}
}

func (s *RedisRateLimitStore) Take(
	ctx context.Context,
	identity string,
	limit int64,
	window time.Duration,
) (RateLimitDecision, error) {
	if s == nil || s.client == nil {
		return RateLimitDecision{}, errors.New("rate limit Redis client is not configured")
	}
	if limit < 1 || window <= 0 {
		return RateLimitDecision{}, errors.New("rate limit and window must be positive")
	}

	windowMillis := window.Milliseconds()
	if windowMillis < 1 {
		windowMillis = 1
	}
	result, err := s.client.Eval(
		ctx,
		redisRateLimitScript,
		[]string{s.prefix + ":" + hashRateLimitIdentity(identity)},
		windowMillis,
	).Slice()
	if err != nil {
		return RateLimitDecision{}, err
	}
	if len(result) != 2 {
		return RateLimitDecision{}, errors.New("rate limit Redis script returned an invalid result")
	}

	count, err := rateLimitInt64(result[0])
	if err != nil {
		return RateLimitDecision{}, err
	}
	ttlMillis, err := rateLimitInt64(result[1])
	if err != nil {
		return RateLimitDecision{}, err
	}
	if ttlMillis < 1 {
		ttlMillis = windowMillis
	}
	remaining := limit - count
	if remaining < 0 {
		remaining = 0
	}

	return RateLimitDecision{
		Allowed:    count <= limit,
		Limit:      limit,
		Remaining:  remaining,
		RetryAfter: time.Duration(ttlMillis) * time.Millisecond,
	}, nil
}

type SharedRateLimitOptions struct {
	Store         RateLimitStore
	Limit         int64
	Window        time.Duration
	Scope         string
	FailClosed    bool
	ExcludedPaths []string
	Logger        *slog.Logger
}

func SharedRateLimit(opts SharedRateLimitOptions) func(http.Handler) http.Handler {
	window := opts.Window
	if window <= 0 {
		window = time.Minute
	}
	scope := strings.TrimSpace(opts.Scope)
	if scope == "" {
		scope = "global"
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	excludedPaths := make(map[string]struct{}, len(opts.ExcludedPaths))
	for _, path := range opts.ExcludedPaths {
		if path = strings.TrimSpace(path); path != "" {
			excludedPaths[path] = struct{}{}
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, excluded := excludedPaths[r.URL.Path]; excluded {
				next.ServeHTTP(w, r)
				return
			}
			if opts.Limit < 1 {
				next.ServeHTTP(w, r)
				return
			}

			if opts.Store == nil {
				if opts.FailClosed {
					writeRateLimitError(w, http.StatusServiceUnavailable, "RATE_LIMIT_STORE_UNAVAILABLE", "Hệ thống kiểm soát lưu lượng đang tạm thời chưa sẵn sàng.", 0)
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			identity := scope + "\x00" + RateLimitIdentity(r)
			decision, err := opts.Store.Take(r.Context(), identity, opts.Limit, window)
			if err != nil {
				logger.Warn("shared rate limit store unavailable", "scope", scope, "error_kind", "rate_limit_store")
				if opts.FailClosed {
					writeRateLimitError(w, http.StatusServiceUnavailable, "RATE_LIMIT_STORE_UNAVAILABLE", "Hệ thống kiểm soát lưu lượng đang tạm thời chưa sẵn sàng.", 0)
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			writeRateLimitHeaders(w, decision)
			if !decision.Allowed {
				writeRateLimitError(w, http.StatusTooManyRequests, "RATE_LIMITED", "Bạn thao tác quá nhanh. Vui lòng thử lại sau.", decision.RetryAfter)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RateLimitIdentity prefers verified JWT context. When the limiter is mounted
// before route-level authentication, it ignores attacker-controlled bearer
// bytes and falls back to the trusted RemoteAddr established by TrustedRealIP.
func RateLimitIdentity(r *http.Request) string {
	if r == nil {
		return "anonymous:unknown"
	}
	userID := strings.TrimSpace(GetUserID(r.Context()))
	tenantID := strings.TrimSpace(GetTenantID(r.Context()))
	if userID != "" {
		if tenantID != "" {
			return "tenant-user:" + tenantID + ":" + userID
		}
		return "user:" + userID
	}

	host := strings.TrimSpace(r.RemoteAddr)
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		host = parsedHost
	}
	if parsedIP := net.ParseIP(host); parsedIP != nil {
		host = parsedIP.String()
	}
	if host == "" {
		host = "unknown"
	}
	return "anonymous:" + host
}

func hashRateLimitIdentity(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])
}

func rateLimitInt64(value any) (int64, error) {
	switch typed := value.(type) {
	case int64:
		return typed, nil
	case string:
		return strconv.ParseInt(typed, 10, 64)
	case []byte:
		return strconv.ParseInt(string(typed), 10, 64)
	default:
		return 0, errors.New("rate limit Redis script returned a non-integer value")
	}
}

func writeRateLimitHeaders(w http.ResponseWriter, decision RateLimitDecision) {
	w.Header().Set("RateLimit-Limit", strconv.FormatInt(decision.Limit, 10))
	w.Header().Set("RateLimit-Remaining", strconv.FormatInt(decision.Remaining, 10))
	if decision.RetryAfter > 0 {
		seconds := int64(math.Ceil(decision.RetryAfter.Seconds()))
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("RateLimit-Reset", strconv.FormatInt(seconds, 10))
		if !decision.Allowed {
			w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		}
	}
}

func writeRateLimitError(w http.ResponseWriter, status int, code, message string, retryAfter time.Duration) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if retryAfter > 0 && w.Header().Get("Retry-After") == "" {
		seconds := int64(math.Ceil(retryAfter.Seconds()))
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}

var _ RateLimitStore = (*RedisRateLimitStore)(nil)
