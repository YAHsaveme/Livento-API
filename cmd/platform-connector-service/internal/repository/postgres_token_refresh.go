package repository

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"strings"
	"time"
)

type connectionTokenQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (r *postgresPlatformRepo) WithConnectionTokenRefresh(ctx context.Context, tenantID, connectionID string, refresh domain.ConnectionTokenRefresh) (*domain.StoredConnectionTokens, error) {
	if strings.TrimSpace(tenantID) == "" || strings.TrimSpace(connectionID) == "" || refresh == nil {
		return nil, domain.ErrValidation
	}
	if r.keyring == nil || !r.keyring.Configured() {
		return nil, domain.ErrCredentialEncryption
	}
	acquireCtx, cancelAcquire := context.WithTimeout(ctx, 35*time.Second)
	defer cancelAcquire()
	tx, err := r.db.BeginTx(acquireCtx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin token refresh: %w", err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		// pgx closes an unusable connection on rollback failure; the transaction lock cannot escape into the pool.
		_ = tx.Rollback(cleanupCtx)
	}()
	if _, err = tx.Exec(acquireCtx, "SET LOCAL lock_timeout='35s'; SET LOCAL idle_in_transaction_session_timeout='40s'"); err != nil {
		return nil, err
	}
	var platform, seller string
	if err := tx.QueryRow(acquireCtx, "SELECT platform,COALESCE(tiktok_shop_seller_id,'') FROM platform_connections WHERE tenant_id=$1 AND id=$2", tenantID, connectionID).Scan(&platform, &seller); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrConnectionNotFound
		}
		return nil, err
	}
	key := "livento:platform-token-refresh:" + tenantID + ":" + connectionID
	if platform == domain.PlatformTikTokShop {
		if seller == "" {
			return nil, domain.ErrPlatformAuthorizationRequired
		}
		key = "livento:shop-seller-refresh:" + tenantID + ":" + seller
	}
	if _, err = tx.Exec(acquireCtx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", key); err != nil {
		return nil, fmt.Errorf("lock token refresh: %w", err)
	}
	if err := acquireCtx.Err(); err != nil {
		return nil, err
	}
	// Once acquired, finish refresh and storage even if the browser disconnects.
	// All database work uses this transaction's connection, including a pool of size one.
	workCtx, cancelWork := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
	defer cancelWork()
	tokens, err := r.scanConnectionTokens(tx.QueryRow(workCtx, `SELECT id, tenant_id, platform, external_account_id,
 access_token_ciphertext, refresh_token_ciphertext, credential_key_id, access_token, refresh_token,
 token_expires_at, refresh_expires_at, status, metadata, xmin::text, COALESCE(tiktok_shop_seller_id,'')
 FROM platform_connections WHERE tenant_id=$1 AND id=$2`, tenantID, connectionID))
	if err != nil {
		return nil, err
	}
	if tokens.Platform != platform || tokens.ShopGrantID != seller {
		return nil, domain.ErrConnectionNotFound
	}
	tokens, err = r.resolveShopGrant(workCtx, tx, tokens)
	if err != nil {
		return nil, err
	}
	changed, err := refresh(workCtx, tokens)
	if err != nil {
		return nil, err
	}
	if changed {
		if platform == domain.PlatformTikTokShop {
			err = r.updateShopGrant(workCtx, tx, tokens)
		} else {
			err = r.updateConnectionTokens(workCtx, tx, connectionID, tokens, tokens.Status)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(workCtx); err != nil {
		return nil, fmt.Errorf("commit token refresh: %w", err)
	}
	return tokens, nil
}
