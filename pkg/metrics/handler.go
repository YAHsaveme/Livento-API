package metrics

import (
	"net/http"
	"strings"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/livento/livento/pkg/config"
)

// Handler returns the standard Prometheus endpoint protected by the configured
// metrics bearer token in production.
func Handler(cfg config.HTTPServerConfig) http.Handler {
	next := promhttp.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimSpace(cfg.MetricsBearerToken)
		if token == "" {
			if cfg.AppEnv == "production" {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		next.ServeHTTP(w, r)
	})
}
