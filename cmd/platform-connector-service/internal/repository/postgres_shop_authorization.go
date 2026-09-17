package repository

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"strings"
	"time"
)

// SaveTikTokShopAuthorization atomically replaces one seller's authorized shop set.
// The provider's complete authorized-shops response is the membership boundary.
func (r *postgresPlatformRepo) SaveTikTokShopAuthorization(ctx context.Context, accounts []domain.AuthorizedShopConnection) ([]domain.PlatformConnection, error) {
	if len(accounts) == 0 {
		return nil, domain.ErrValidation
	}
	grant := accounts[0].Tokens
	if grant.TenantID == "" || strings.TrimSpace(grant.ShopSellerOpenID) == "" || grant.AccessToken == "" || grant.RefreshToken == "" || !grant.AccessExpiresAt.After(time.Now()) || !grant.RefreshExpiresAt.After(time.Now()) {
		return nil, domain.ErrValidation
	}
	ids := make([]string, 0, len(accounts))
	seen := map[string]bool{}
	for _, account := range accounts {
		t := account.Tokens
		if t.Platform != domain.PlatformTikTokShop || t.TenantID != grant.TenantID || t.ShopSellerOpenID != grant.ShopSellerOpenID || t.AccessToken != grant.AccessToken || t.RefreshToken != grant.RefreshToken || !t.AccessExpiresAt.Equal(grant.AccessExpiresAt) || !t.RefreshExpiresAt.Equal(grant.RefreshExpiresAt) || t.Scope != grant.Scope || t.ExternalAccountID == "" || seen[t.ExternalAccountID] {
			return nil, domain.ErrValidation
		}
		cipher, _ := account.Metadata["shop_cipher"].(string)
		pending, _ := account.Metadata["authorization_pending_shop_sync"].(bool)
		if strings.TrimSpace(cipher) == "" && !(pending && len(accounts) == 1 && t.ExternalAccountID == grant.ShopSellerOpenID) {
			return nil, domain.ErrValidation
		}
		seen[t.ExternalAccountID] = true
		ids = append(ids, t.ExternalAccountID)
	}
	access, refresh, key, err := r.encryptTokens(grant.TenantID, "tiktok_shop_seller", grant.ShopSellerOpenID, grant.AccessToken, grant.RefreshToken)
	if err != nil {
		return nil, err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackShopTx(ctx, tx)
	_, err = tx.Exec(ctx, `INSERT INTO tiktok_shop_seller_grants
 (tenant_id,seller_open_id,access_token_ciphertext,refresh_token_ciphertext,credential_key_id,token_expires_at,refresh_expires_at,scopes)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)
 ON CONFLICT(tenant_id,seller_open_id) DO UPDATE SET
 access_token_ciphertext=EXCLUDED.access_token_ciphertext,refresh_token_ciphertext=EXCLUDED.refresh_token_ciphertext,
 credential_key_id=EXCLUDED.credential_key_id,token_expires_at=EXCLUDED.token_expires_at,refresh_expires_at=EXCLUDED.refresh_expires_at,
 scopes=EXCLUDED.scopes,authorized_at=clock_timestamp(),updated_at=clock_timestamp()`, grant.TenantID, grant.ShopSellerOpenID, access, refresh, key, grant.AccessExpiresAt, grant.RefreshExpiresAt, grant.Scope)
	if err != nil {
		return nil, err
	}
	result := make([]domain.PlatformConnection, 0, len(accounts))
	for _, account := range accounts {
		metadata := make(map[string]any, len(account.Metadata)+3)
		for k, v := range account.Metadata {
			metadata[k] = v
		}
		metadata["seller_open_id"] = grant.ShopSellerOpenID
		metadata["seller_user_type"] = 0
		metadata["scopes"] = splitConnectionScopes(grant.Scope)
		metadataJSON, err := json.Marshal(metadata)
		if err != nil {
			return nil, err
		}
		id := account.Tokens.ConnectionID
		if id == "" {
			id = uuid.NewString()
		}
		connection, err := scanConnection(tx.QueryRow(ctx, `INSERT INTO platform_connections
 (id,tenant_id,platform,external_account_id,account_name,status,metadata,token_expires_at,refresh_expires_at,tiktok_shop_seller_id)
 VALUES($1,$2,'tiktok_shop',$3,$4,'active',$5,$6,$7,$8)
 ON CONFLICT(tenant_id,platform,external_account_id) DO UPDATE SET
 account_name=EXCLUDED.account_name,status='active',metadata=EXCLUDED.metadata,
 token_expires_at=EXCLUDED.token_expires_at,refresh_expires_at=EXCLUDED.refresh_expires_at,
 tiktok_shop_seller_id=EXCLUDED.tiktok_shop_seller_id,updated_at=clock_timestamp(),
 access_token=NULL,refresh_token=NULL,access_token_ciphertext=NULL,refresh_token_ciphertext=NULL,credential_key_id=NULL
 RETURNING `+connectionColumns, id, grant.TenantID, account.Tokens.ExternalAccountID, account.Name, metadataJSON, grant.AccessExpiresAt, grant.RefreshExpiresAt, grant.ShopSellerOpenID))
		if err != nil {
			return nil, err
		}
		result = append(result, *connection)
	}
	// Removed shops and a former pending-seller placeholder lose membership.
	_, err = tx.Exec(ctx, `UPDATE platform_connections SET status='disconnected',tiktok_shop_seller_id=NULL,
 access_token=NULL,refresh_token=NULL,access_token_ciphertext=NULL,refresh_token_ciphertext=NULL,credential_key_id=NULL,updated_at=clock_timestamp()
 WHERE tenant_id=$1 AND platform='tiktok_shop' AND tiktok_shop_seller_id=$2 AND NOT(external_account_id=ANY($3::text[]))`, grant.TenantID, grant.ShopSellerOpenID, ids)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}

func rollbackShopTx(ctx context.Context, tx pgx.Tx) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = tx.Rollback(cleanup)
}
