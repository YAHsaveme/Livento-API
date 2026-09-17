package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

// One atomic reservation enforces 3s spacing across API calls, workers and replicas.
// Use the database clock; application clock skew must not create extra quota.
func (r *postgresPlatformRepo) AcquireTikTokStatusRead(ctx context.Context, account string) (bool, error) {
	if account == "" {
		return false, domain.ErrValidation
	}
	tag, err := r.db.Exec(ctx, `INSERT INTO tiktok_status_read_limits(external_account_id,next_allowed_at)
 VALUES($1,clock_timestamp()+INTERVAL '3 seconds') ON CONFLICT(external_account_id) DO UPDATE
 SET next_allowed_at=clock_timestamp()+INTERVAL '3 seconds'
 WHERE tiktok_status_read_limits.next_allowed_at<=clock_timestamp()`, account)
	return tag.RowsAffected() == 1, err
}

func (r *postgresPlatformRepo) ClaimTikTokPublicationCheck(ctx context.Context) (*domain.TikTokPublicationCheck, error) {
	item := &domain.TikTokPublicationCheck{}
	err := r.db.QueryRow(ctx, `WITH candidate AS (
 SELECT p.id FROM tiktok_publications p JOIN platform_connections c ON c.tenant_id=p.tenant_id AND c.id=p.connection_id
 WHERE p.publish_id IS NOT NULL AND p.status_check_after<=CURRENT_TIMESTAMP
 AND p.created_at>=CURRENT_TIMESTAMP-INTERVAL '72 hours'
 AND (p.status NOT IN ('PUBLISH_COMPLETE','FAILED') OR (p.status='PUBLISH_COMPLETE' AND p.privacy_level='PUBLIC_TO_EVERYONE' AND cardinality(p.post_ids)=0))
 AND c.platform='tiktok' AND c.status='active' AND c.external_account_id=p.external_account_id
 ORDER BY p.status_check_after,p.id FOR UPDATE OF p SKIP LOCKED LIMIT 1
 ) UPDATE tiktok_publications p SET status_check_attempt=p.status_check_attempt+1,
 status_check_after=clock_timestamp()+INTERVAL '2 minutes' FROM candidate WHERE p.id=candidate.id
 RETURNING p.id,p.tenant_id,p.connection_id,p.publish_id,p.status_check_attempt`).Scan(&item.ID, &item.TenantID, &item.ConnectionID, &item.PublishID, &item.Attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return item, nil
}

func (r *postgresPlatformRepo) FinishTikTokPublicationCheck(ctx context.Context, item domain.TikTokPublicationCheck, delay time.Duration) error {
	if delay < 3*time.Second || delay > time.Hour {
		return domain.ErrValidation
	}
	// A worker whose lease expired cannot overwrite a later claim's schedule.
	_, err := r.db.Exec(ctx, `UPDATE tiktok_publications SET status_check_after=clock_timestamp()+$6*INTERVAL '1 millisecond'
 WHERE id=$1 AND tenant_id=$2 AND connection_id=$3 AND publish_id=$4 AND status_check_attempt=$5
 AND status_check_after>clock_timestamp()`, item.ID, item.TenantID, item.ConnectionID, item.PublishID, item.Attempt, delay.Milliseconds())
	return err
}
