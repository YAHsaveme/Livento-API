package contract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharedRateLimitRemainsReplicaSafeAndFailClosed(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")

	middlewareSource := readContractFile(t, filepath.Join(repositoryRoot, "pkg", "middleware", "rate_limit.go"))
	for _, required := range []string{
		"redis.call('INCR', KEYS[1])",
		"redis.call('PEXPIRE', KEYS[1], ARGV[1])",
		"redis.call('PTTL', KEYS[1])",
		"hashRateLimitIdentity(identity)",
		"sha256.Sum256([]byte(identity))",
		"ExcludedPaths []string",
		`w.Header().Set("RateLimit-Reset", strconv.FormatInt(seconds, 10))`,
	} {
		if !strings.Contains(middlewareSource, required) {
			t.Errorf("shared rate-limit middleware is missing %q", required)
		}
	}
	for _, forbidden := range []string{
		`r.Header.Get("Authorization")`,
		`return "bearer:"`,
		`time.Now().Add(decision.RetryAfter).Unix()`,
	} {
		if strings.Contains(middlewareSource, forbidden) {
			t.Errorf("shared rate-limit middleware contains unsafe or non-standard behavior %q", forbidden)
		}
	}

	routerSource := readContractFile(t, filepath.Join(repositoryRoot, "pkg", "httpserver", "router.go"))
	for _, required := range []string{
		"NewBaseRouterWithRateLimitStore",
		"store != nil || cfg.RateLimitFailClosed",
		`ExcludedPaths: []string{"/healthz", "/readyz", "/metrics"}`,
		`"RateLimit-Limit", "RateLimit-Remaining", "RateLimit-Reset", "Retry-After"`,
	} {
		if !strings.Contains(routerSource, required) {
			t.Errorf("shared HTTP router is missing %q", required)
		}
	}

	configurationSource := readContractFile(t, filepath.Join(repositoryRoot, "pkg", "config", "config.go"))
	for _, required := range []string{
		`GetEnv("RATE_LIMIT_REDIS_PREFIX", "livento:ratelimit")`,
		`GetEnvBool("RATE_LIMIT_FAIL_CLOSED", appEnv == "production")`,
		`if appEnv == "production" {`,
		`rateLimitFailClosed = true`,
	} {
		if !strings.Contains(configurationSource, required) {
			t.Errorf("HTTP configuration is missing fail-closed guard %q", required)
		}
	}

	for _, service := range []string{"auth-service", "customer-service", "moderation-service"} {
		mainSource := readContractFile(t, filepath.Join(repositoryRoot, "cmd", service, "main.go"))
		for _, required := range []string{
			"NewRedisRateLimitStore(redisClient",
			"NewBaseRouterWithRateLimitStore",
			"redisClient.Ping(",
		} {
			if !strings.Contains(mainSource, required) {
				t.Errorf("%s is missing shared quota/readiness contract %q", service, required)
			}
		}
	}

	for _, relativePath := range []string{
		".env.example",
		"docker-compose.yaml",
		filepath.Join("deployments", "free-preview", ".env.example"),
		filepath.Join("deployments", "k8s", "configmap.yaml"),
		filepath.Join("infrastructure", "modules", "ecs-services", "locals.tf"),
	} {
		content := readContractFile(t, filepath.Join(repositoryRoot, relativePath))
		for _, required := range []string{
			"RATE_LIMIT_GLOBAL_PER_MINUTE",
			"RATE_LIMIT_FAIL_CLOSED",
			"RATE_LIMIT_REDIS_PREFIX",
		} {
			if !strings.Contains(content, required) {
				t.Errorf("%s is missing %q", relativePath, required)
			}
		}
	}

	for _, relativePath := range []string{
		filepath.Join("deployments", "free-preview", ".env.example"),
		filepath.Join("infrastructure", "modules", "ecs-services", "locals.tf"),
	} {
		content := readContractFile(t, filepath.Join(repositoryRoot, relativePath))
		if !strings.Contains(content, "RATE_LIMIT_FAIL_CLOSED") || !strings.Contains(content, "true") {
			t.Errorf("%s must keep the production-style shared quota fail closed", relativePath)
		}
	}

	for _, relativePath := range []string{
		filepath.Join("docs", "architecture", "shared-rate-limiting.md"),
		filepath.Join("scripts", "production", "Test-LiventoProductionReadiness.ps1"),
	} {
		if _, err := os.Stat(filepath.Join(repositoryRoot, relativePath)); err != nil {
			t.Errorf("shared rate-limit release artifact is missing: %s: %v", relativePath, err)
		}
	}
}
