package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func (r *postgresPlatformRepo) RegisterOAuthState(ctx context.Context, platform, tenantID, actorID, state string, expiresAt time.Time) error {
	if strings.TrimSpace(platform) == "" || strings.TrimSpace(tenantID) == "" || strings.TrimSpace(actorID) == "" || state == "" || expiresAt.IsZero() {
		return domain.ErrValidation
	}
	digest := sha256.Sum256([]byte(state))
	// Bound cleanup per authorization request and skip rows another replica owns.
	result, err := r.db.Exec(ctx, `
 WITH expired AS (
  DELETE FROM platform_oauth_states WHERE state_hash IN (
   SELECT state_hash FROM platform_oauth_states
   WHERE expires_at < CURRENT_TIMESTAMP - INTERVAL '24 hours'
   ORDER BY expires_at LIMIT 1000 FOR UPDATE SKIP LOCKED
  )
 )
 INSERT INTO platform_oauth_states(state_hash, platform, tenant_id, actor_id, expires_at)
 VALUES ($1, $2, $3, $4, $5) ON CONFLICT (state_hash) DO NOTHING`, digest[:], platform, tenantID, actorID, expiresAt)
	if err != nil {
		return fmt.Errorf("register OAuth request: %w", err)
	}
	if result.RowsAffected() != 1 {
		return domain.ErrOAuthStateUnavailable
	}
	return nil
}

func (r *postgresPlatformRepo) ConsumeOAuthState(ctx context.Context, platform, tenantID, actorID, state string, now time.Time) error {
	if strings.TrimSpace(platform) == "" || strings.TrimSpace(tenantID) == "" || strings.TrimSpace(actorID) == "" || state == "" || now.IsZero() {
		return domain.ErrOAuthStateUnavailable
	}
	digest := sha256.Sum256([]byte(state))
	// Committed before the provider call: retries, crashes and replicas cannot exchange twice.
	result, err := r.db.Exec(ctx, `UPDATE platform_oauth_states SET consumed_at=$5
 WHERE state_hash=$1 AND platform=$2 AND tenant_id=$3 AND actor_id=$4
 AND consumed_at IS NULL AND expires_at > $5 AND expires_at > CURRENT_TIMESTAMP`,
		digest[:], platform, tenantID, actorID, now)
	if err != nil {
		return fmt.Errorf("consume OAuth request: %w", err)
	}
	if result.RowsAffected() != 1 {
		return domain.ErrOAuthStateUnavailable
	}
	return nil
}
