package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/pkg/accountpolicy"
	"github.com/livento/livento/pkg/config"
)

const (
	UserIDKey    contextKey = "user_id"
	UserEmailKey contextKey = "user_email"
)

type Claims struct {
	EmailVerified bool   `json:"email_verified,omitempty"`
	LegalVersion  string `json:"legal_version,omitempty"`
	jwt.RegisteredClaims
	TokenType    string            `json:"token_type"`
	UserID       string            `json:"user_id"`
	Email        string            `json:"email"`
	TenantID     string            `json:"tenant_id,omitempty"`
	TenantIDs    []string          `json:"tenant_ids,omitempty"`
	WorkspaceID  string            `json:"workspace_id,omitempty"`
	WorkspaceIDs []string          `json:"workspace_ids,omitempty"`
	Role         string            `json:"role,omitempty"`
	Permissions  []string          `json:"permissions,omitempty"`
	TenantRoles  map[string]string `json:"tenant_roles,omitempty"`
}

func Auth(jwtCfg config.JWTConfig) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.TrimSpace(jwtCfg.Secret) == "" {
				http.Error(w, "Internal Server Error: auth secret is not configured", http.StatusInternalServerError)
				return
			}

			authHeader := r.Header.Get("Authorization")
			if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
				http.Error(w, "Unauthorized: missing or invalid token", http.StatusUnauthorized)
				return
			}

			tokenStr := strings.TrimPrefix(authHeader, "Bearer ")

			parserOptions := []jwt.ParserOption{jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()})}
			if issuer := strings.TrimSpace(jwtCfg.Issuer); issuer != "" {
				parserOptions = append(parserOptions, jwt.WithIssuer(issuer))
			}
			if audience := strings.TrimSpace(jwtCfg.Audience); audience != "" {
				parserOptions = append(parserOptions, jwt.WithAudience(audience))
			}

			token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (interface{}, error) {
				if t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
					return nil, errors.New("unexpected signing method")
				}
				return []byte(jwtCfg.Secret), nil
			}, parserOptions...)

			if err != nil || !token.Valid {
				http.Error(w, "Unauthorized: invalid token", http.StatusUnauthorized)
				return
			}

			claims, ok := token.Claims.(*Claims)
			if !ok || strings.TrimSpace(claims.UserID) == "" {
				http.Error(w, "Unauthorized: invalid claims", http.StatusUnauthorized)
				return
			}
			if claims.TokenType == "refresh" || (jwtCfg.RequireTokenType && claims.TokenType != "access") {
				http.Error(w, "Unauthorized: invalid token type", http.StatusUnauthorized)
				return
			}
			// A platform operator token can never enter merchant route context,
			// even when legacy merchant token-type enforcement is disabled.
			if claims.TokenType == "platform_admin" || claims.Role == "platform_admin" {
				http.Error(w, "Forbidden: platform administrator identity is isolated", http.StatusForbidden)
				return
			}

			if jwtCfg.RequireAccountVerification && (!claims.EmailVerified || claims.LegalVersion != accountpolicy.CurrentLegalVersion) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": map[string]string{"code": "ACCOUNT_VERIFICATION_REQUIRED", "message": "Vui lòng xác minh email và đồng ý điều khoản trước khi sử dụng."}})
				return
			}
			ctx := context.WithValue(r.Context(), UserIDKey, claims.UserID)
			ctx = context.WithValue(ctx, UserEmailKey, claims.Email)
			ctx = context.WithValue(ctx, ClaimsKey, claims)
			if tenantIDs := normalizeTenantIDs(claims.TenantID, claims.WorkspaceID, claims.TenantIDs, claims.WorkspaceIDs); len(tenantIDs) > 0 {
				ctx = context.WithValue(ctx, TenantIDsKey, tenantIDs)
				ctx = context.WithValue(ctx, TenantIDKey, tenantIDs[0])
			}
			if role := strings.TrimSpace(claims.Role); role != "" {
				ctx = context.WithValue(ctx, TenantRoleKey, role)
			}
			if permissions := normalizeStrings(claims.Permissions); len(permissions) > 0 {
				ctx = context.WithValue(ctx, PermissionsKey, permissions)
			}
			if tenantRoles := normalizeTenantRoles(claims.TenantRoles); len(tenantRoles) > 0 {
				ctx = context.WithValue(ctx, TenantRolesKey, tenantRoles)
			}

			if claims.TenantID != "" {
				ctx = context.WithValue(ctx, TenantIDKey, claims.TenantID)
			}
			if claims.Role != "" {
				ctx = context.WithValue(ctx, TenantRoleKey, claims.Role)
			}

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func GetClaims(ctx context.Context) *Claims {
	if val, ok := ctx.Value(ClaimsKey).(*Claims); ok {
		return val
	}
	return nil
}

func GetUserID(ctx context.Context) string {
	if val, ok := ctx.Value(UserIDKey).(string); ok {
		return val
	}
	return ""
}

func GetUserEmail(ctx context.Context) string {
	if val, ok := ctx.Value(UserEmailKey).(string); ok {
		return val
	}
	return ""
}

func normalizeTenantIDs(singleTenantID, singleWorkspaceID string, tenantIDs, workspaceIDs []string) []string {
	values := make([]string, 0, 2+len(tenantIDs)+len(workspaceIDs))
	values = append(values, singleTenantID, singleWorkspaceID)
	values = append(values, tenantIDs...)
	values = append(values, workspaceIDs...)
	return normalizeStrings(values)
}

func normalizeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func normalizeTenantRoles(values map[string]string) map[string]string {
	out := make(map[string]string, len(values))
	for tenantID, role := range values {
		tenantID = strings.TrimSpace(tenantID)
		role = strings.TrimSpace(role)
		if tenantID != "" && role != "" {
			out[tenantID] = role
		}
	}
	return out
}
