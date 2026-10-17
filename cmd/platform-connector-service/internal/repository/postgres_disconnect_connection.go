package repository

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func (r *postgresPlatformRepo) disconnectConnection(ctx context.Context, tenantID, connectionID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackShopTx(ctx, tx)
	var seller string
	err = tx.QueryRow(ctx, `SELECT COALESCE(tiktok_shop_seller_id,'') FROM platform_connections WHERE tenant_id=$1 AND id=$2`, tenantID, connectionID).Scan(&seller)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrConnectionNotFound
	}
	if err != nil {
		return err
	}
	// Match authorization/refresh lock order: grant row before membership row.
	if seller != "" {
		if _, err = tx.Exec(ctx, `SELECT 1 FROM tiktok_shop_seller_grants WHERE tenant_id=$1 AND seller_open_id=$2 FOR UPDATE`, tenantID, seller); err != nil {
			return err
		}
	}
	var currentSeller, currentStatus string
	err = tx.QueryRow(ctx, `SELECT COALESCE(tiktok_shop_seller_id,''), COALESCE(status,'') FROM platform_connections WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenantID, connectionID).Scan(&currentSeller, &currentStatus)
	if errors.Is(err, pgx.ErrNoRows) || currentSeller != seller {
		return domain.ErrConnectionNotFound
	}
	if err != nil {
		return err
	}
	if currentStatus == domain.ConnectionStatusDisconnected {
		return nil // a concurrent or repeated disconnect already did it: nothing changes, so no second audit event
	}
	// A Page that a session is preparing or running on must not disappear under it. The connection row is locked
	// above; a session that starts later sees the disconnected status.
	var inUse bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM stream_sessions WHERE tenant_id=$1 AND platform_connection_id=$2
 AND status IN ('preparing','ready','live','paused','ending'))`, tenantID, connectionID).Scan(&inUse)
	if err != nil {
		return err
	}
	if inUse {
		return domain.ErrConnectionInUse
	}
	_, err = tx.Exec(ctx, `UPDATE platform_connections SET status='disconnected',tiktok_shop_seller_id=NULL,
 access_token=NULL,refresh_token=NULL,access_token_ciphertext=NULL,refresh_token_ciphertext=NULL,credential_key_id=NULL,updated_at=clock_timestamp()
 WHERE tenant_id=$1 AND id=$2`, tenantID, connectionID)
	if err != nil {
		return err
	}
	if actor := domain.ActorFrom(ctx); actor != "" {
		if _, err = tx.Exec(ctx, `INSERT INTO tenant_audit_events (tenant_id, actor_user_id, action, target_type, target_id)
 VALUES ($1,$2,'platform.disconnect','platform_connection',$3)`, tenantID, actor, connectionID); err != nil {
			return err
		}
	}
	if seller != "" {
		_, err = tx.Exec(ctx, `DELETE FROM tiktok_shop_seller_grants g WHERE tenant_id=$1 AND seller_open_id=$2
 AND NOT EXISTS(SELECT 1 FROM platform_connections c WHERE c.tenant_id=g.tenant_id AND c.tiktok_shop_seller_id=g.seller_open_id)`, tenantID, seller)
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
