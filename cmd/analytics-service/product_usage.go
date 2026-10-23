package main

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	analyticsconfig "github.com/livento/livento/cmd/analytics-service/internal/config"
	analyticshttp "github.com/livento/livento/cmd/analytics-service/internal/delivery/http"
	pkgconfig "github.com/livento/livento/pkg/config"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
)

func validateProductUsageConfig(c analyticsconfig.Config) error {
	if !c.ProductUsageEnabled {
		return nil
	}
	if len(c.ProductUsageSalt) < 32 || strings.TrimSpace(c.ProductUsageSalt) != c.ProductUsageSalt {
		return fmt.Errorf("ANALYTICS_PRODUCT_USAGE_SALT must contain at least 32 characters")
	}
	if c.ProductUsageSalt == c.WebTrafficVisitorHashSalt || c.ProductUsageSalt == c.ViewerHashSalt || c.ProductUsageSalt == pkgconfig.LoadJWTConfig().Secret {
		return fmt.Errorf("product usage salt must be independent")
	}
	if c.ProductUsageRetentionDays < 1 || c.ProductUsageRetentionDays > 365 {
		return fmt.Errorf("product usage retention must be 1..365 days")
	}
	if c.ProductUsageRateLimitPerMinute < 1 || c.ProductUsageRateLimitPerMinute > 600 {
		return fmt.Errorf("product usage rate limit must be 1..600")
	}
	return nil
}
func registerProductUsageRoutes(r chi.Router, c analyticsconfig.Config, h *analyticshttp.Handler, store pkgmiddleware.RateLimitStore, membership []func(http.Handler) http.Handler) {
	enabled := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if !c.ProductUsageEnabled {
				writeJSON(w, 503, map[string]any{"success": false, "error": map[string]string{"code": "PRODUCT_USAGE_DISABLED"}})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	limit := pkgmiddleware.SharedRateLimit(pkgmiddleware.SharedRateLimitOptions{Store: store, Limit: int64(c.ProductUsageRateLimitPerMinute), Window: time.Minute, Scope: "product-usage", FailClosed: true})
	r.Group(func(r chi.Router) {
		r.Use(enabled, pkgmiddleware.Auth(pkgconfig.LoadJWTConfig()), limit)
		r.Get("/api/v1/analytics/product-usage/consent", h.ProductConsent)
		r.Post("/api/v1/analytics/product-usage/consent", h.ProductConsent)
	})
	r.Group(func(r chi.Router) {
		r.Use(enabled, pkgmiddleware.Auth(pkgconfig.LoadJWTConfig()))
		if len(membership) > 0 && membership[0] != nil {
			r.Use(membership[0])
		} else {
			r.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					writeJSON(w, 503, map[string]string{"code": "WORKSPACE_MEMBERSHIP_UNAVAILABLE"})
				})
			})
		}
		r.Use(pkgmiddleware.WorkspaceContext, limit)
		r.Post("/api/v1/workspaces/{tenantID}/analytics/product-usage/events", h.ProductEvents)
	})
}
