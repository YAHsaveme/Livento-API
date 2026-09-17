package repository

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
	"time"
)

func (r *postgresPlatformRepo) GetTikTokPublicationByAccountPublishID(ctx context.Context, account, publish string) (*domain.TikTokPublication, error) {
	return scanPublication(r.db.QueryRow(ctx, "SELECT "+publicationColumns+" FROM tiktok_publications WHERE external_account_id=$1 AND publish_id=$2", account, publish))
}

// Resolve by the immutable provider receipt, never by whichever workspace most recently connected the account.
// A row lock serializes polling and all webhook deliveries for this publication.
func (r *postgresPlatformRepo) ApplyTikTokPublicationWebhook(ctx context.Context, event domain.TikTokPublicationWebhook) error {
	if event.ExternalAccountID == "" || event.PublishID == "" || event.CreatedAt.IsZero() {
		return domain.ErrValidation
	}
	state := ""
	switch event.Event {
	case tiktok.EventPostPublishComplete, tiktok.EventPostPublishPubliclyAvailable:
		state = "PUBLISH_COMPLETE"
	case tiktok.EventPostPublishFailed:
		state = "FAILED"
	case tiktok.EventPostPublishInboxDelivered:
		state = "SEND_TO_USER_INBOX"
	case tiktok.EventPostPublishNoLongerPubliclyAvailable:
	default:
		return domain.ErrValidation
	}
	visibility := event.Event == tiktok.EventPostPublishPubliclyAvailable || event.Event == tiktok.EventPostPublishNoLongerPubliclyAvailable
	if visibility && event.PostID == "" {
		return domain.ErrValidation
	}
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	var id string
	err = tx.QueryRow(ctx, "SELECT id FROM tiktok_publications WHERE external_account_id=$1 AND publish_id=$2 FOR UPDATE", event.ExternalAccountID, event.PublishID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrPublicationNotFound
	}
	if err != nil {
		return err
	}
	// Completion is conclusive. Delayed inbox/failure notifications cannot undo it;
	// explicit completion can repair a failure that was observed before publication.
	_, err = tx.Exec(ctx, `UPDATE tiktok_publications SET
 status=CASE WHEN $2='PUBLISH_COMPLETE' THEN $2 WHEN status IN ('PUBLISH_COMPLETE','FAILED') OR $2='' THEN status ELSE $2 END,
 fail_reason=CASE WHEN $2='PUBLISH_COMPLETE' THEN '' WHEN status NOT IN ('PUBLISH_COMPLETE','FAILED') AND $2='FAILED' THEN $3 ELSE fail_reason END,
 last_webhook_at=clock_timestamp(),updated_at=clock_timestamp() WHERE id=$1`, id, state, event.Reason)
	if err != nil {
		return err
	}
	if visibility {
		public := event.Event == tiktok.EventPostPublishPubliclyAvailable
		tag, err := tx.Exec(ctx, `INSERT INTO tiktok_publication_visibility(publication_id,post_id,is_public,event_created_at) VALUES($1,$2,$3,$4)
   ON CONFLICT(publication_id,post_id) DO UPDATE SET is_public=EXCLUDED.is_public,event_created_at=EXCLUDED.event_created_at
   WHERE tiktok_publication_visibility.event_created_at < EXCLUDED.event_created_at
     OR (tiktok_publication_visibility.event_created_at=EXCLUDED.event_created_at AND NOT EXCLUDED.is_public)`, id, event.PostID, public, event.CreatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			_, err = tx.Exec(ctx, `UPDATE tiktok_publications SET post_ids=CASE WHEN $3 THEN
      ARRAY(SELECT DISTINCT value FROM unnest(array_append(post_ids,$2::text)) AS value ORDER BY value)
      ELSE array_remove(post_ids,$2::text) END WHERE id=$1`, id, event.PostID, public)
			if err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}
