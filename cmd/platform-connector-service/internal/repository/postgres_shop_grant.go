package repository

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func (r *postgresPlatformRepo) resolveShopGrant(ctx context.Context, q connectionTokenQueryer, tokens *domain.StoredConnectionTokens) (*domain.StoredConnectionTokens, error) {
	if tokens.Platform != domain.PlatformTikTokShop {
		return tokens, nil
	}
	if tokens.Status != domain.ConnectionStatusActive {
		tokens.AccessToken = ""
		tokens.RefreshToken = ""
		return tokens, nil
	}
	if tokens.ShopGrantID == "" || tokens.ShopSellerOpenID != tokens.ShopGrantID {
		return nil, domain.ErrPlatformAuthorizationRequired
	}
	if r.keyring == nil || !r.keyring.Configured() {
		return nil, domain.ErrCredentialEncryption
	}
	var access, refresh []byte
	var key string
	err := q.QueryRow(ctx, `SELECT g.access_token_ciphertext,g.refresh_token_ciphertext,g.credential_key_id,g.token_expires_at,g.refresh_expires_at,g.scopes,g.xmin::text,c.xmin::text
 FROM tiktok_shop_seller_grants g JOIN platform_connections c
 ON c.tenant_id=g.tenant_id AND c.tiktok_shop_seller_id=g.seller_open_id
 WHERE g.tenant_id=$1 AND g.seller_open_id=$2 AND c.id=$3
 AND c.platform='tiktok_shop' AND c.status='active' AND c.external_account_id=$4`, tokens.TenantID, tokens.ShopGrantID, tokens.ConnectionID, tokens.ExternalAccountID).Scan(&access, &refresh, &key, &tokens.AccessExpiresAt, &tokens.RefreshExpiresAt, &tokens.Scope, &tokens.ShopGrantRevision, &tokens.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrPlatformAuthorizationRequired
	}
	if err != nil {
		return nil, err
	}
	tokens.AccessToken, err = r.keyring.Decrypt(access, key, credentialAAD(tokens.TenantID, "tiktok_shop_seller", tokens.ShopGrantID, "access"))
	if err != nil {
		return nil, err
	}
	tokens.RefreshToken, err = r.keyring.Decrypt(refresh, key, credentialAAD(tokens.TenantID, "tiktok_shop_seller", tokens.ShopGrantID, "refresh"))
	if err != nil {
		return nil, err
	}
	return tokens, nil
}

func (r *postgresPlatformRepo) updateShopGrant(ctx context.Context, tx pgx.Tx, tokens *domain.StoredConnectionTokens) error {
	if tokens.ShopGrantID == "" || tokens.ShopGrantRevision == "" || tokens.Revision == "" || tokens.ShopGrantID != tokens.ShopSellerOpenID || tokens.Status != domain.ConnectionStatusActive {
		return domain.ErrPlatformAuthorizationRequired
	}
	access, refresh, key, err := r.encryptTokens(tokens.TenantID, "tiktok_shop_seller", tokens.ShopGrantID, tokens.AccessToken, tokens.RefreshToken)
	if err != nil {
		return err
	}
	// Reconnect may replace the grant during the provider call; disconnect may
	// remove this membership. Neither operation can be overwritten by stale work.
	err = tx.QueryRow(ctx, `UPDATE tiktok_shop_seller_grants g SET access_token_ciphertext=$3,refresh_token_ciphertext=$4,
 credential_key_id=$5,token_expires_at=$6,refresh_expires_at=$7,scopes=$8,updated_at=clock_timestamp()
 WHERE tenant_id=$1 AND seller_open_id=$2 AND xmin::text=$9
 AND EXISTS(SELECT 1 FROM platform_connections c WHERE c.tenant_id=$1 AND c.id=$10
 AND c.tiktok_shop_seller_id=$2 AND c.status='active' AND c.xmin::text=$11)
 RETURNING xmin::text`, tokens.TenantID, tokens.ShopGrantID, access, refresh, key, tokens.AccessExpiresAt, tokens.RefreshExpiresAt, tokens.Scope, tokens.ShopGrantRevision, tokens.ConnectionID, tokens.Revision).Scan(&tokens.ShopGrantRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrConnectionNotFound
	}
	if err != nil {
		return err
	}
	scopes, err := json.Marshal(splitConnectionScopes(tokens.Scope))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE platform_connections SET token_expires_at=$3,refresh_expires_at=$4,
 metadata=metadata || jsonb_build_object('scopes',$5::jsonb,'scope',$6::text),updated_at=clock_timestamp()
 WHERE tenant_id=$1 AND platform='tiktok_shop' AND tiktok_shop_seller_id=$2 AND status='active'`, tokens.TenantID, tokens.ShopGrantID, tokens.AccessExpiresAt, tokens.RefreshExpiresAt, scopes, tokens.Scope)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, `SELECT xmin::text FROM platform_connections WHERE tenant_id=$1 AND id=$2`, tokens.TenantID, tokens.ConnectionID).Scan(&tokens.Revision)
}
