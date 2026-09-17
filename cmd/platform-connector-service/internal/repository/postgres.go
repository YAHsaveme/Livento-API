package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/credential"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"strings"
	"time"
)

const connectionColumns = `
	id, tenant_id, platform, external_account_id, account_name, status,
	token_expires_at, refresh_expires_at, metadata, created_at, updated_at`

type postgresPlatformRepo struct {
	db      *pgxpool.Pool
	keyring *credential.Keyring
}

func NewPostgresPlatformRepository(db *pgxpool.Pool, keyring *credential.Keyring) domain.PlatformRepository {
	return &postgresPlatformRepo{db: db, keyring: keyring}
}

func (r *postgresPlatformRepo) UpsertConnection(ctx context.Context, tokens *domain.StoredConnectionTokens, accountName string, metadata map[string]any) (*domain.PlatformConnection, error) {
	platform := strings.ToLower(strings.TrimSpace(tokens.Platform))
	if platform == "" {
		platform = domain.PlatformTikTok
	}
	if platform == domain.PlatformTikTokShop {
		return nil, domain.ErrValidation
	}
	accessCiphertext, refreshCiphertext, keyID, err := r.encryptTokens(tokens.TenantID, platform, tokens.ExternalAccountID, tokens.AccessToken, tokens.RefreshToken)
	if err != nil {
		return nil, err
	}
	metadataJSON, err := marshalJSON(metadata)
	if err != nil {
		return nil, err
	}

	query := `
		INSERT INTO platform_connections (
			id, tenant_id, platform, external_account_id, account_name,
			access_token, refresh_token, access_token_ciphertext, refresh_token_ciphertext,
			credential_key_id, credential_version, token_expires_at, refresh_expires_at,
			status, metadata, created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, NULL, NULL, $6, $7, $8, 1, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (tenant_id, platform, external_account_id) DO UPDATE SET
			account_name = EXCLUDED.account_name,
			access_token = NULL,
			refresh_token = NULL,
			access_token_ciphertext = EXCLUDED.access_token_ciphertext,
			refresh_token_ciphertext = EXCLUDED.refresh_token_ciphertext,
			credential_key_id = EXCLUDED.credential_key_id,
			credential_version = EXCLUDED.credential_version,
			token_expires_at = EXCLUDED.token_expires_at,
			refresh_expires_at = EXCLUDED.refresh_expires_at,
			status = EXCLUDED.status,
			metadata = EXCLUDED.metadata,
			updated_at = EXCLUDED.updated_at
		RETURNING id`

	now := time.Now().UTC()
	connectionID := tokens.ConnectionID
	if connectionID == "" {
		connectionID = uuid.New().String()
	}

	var returnedID string
	err = r.db.QueryRow(ctx, query,
		connectionID,
		tokens.TenantID,
		platform,
		tokens.ExternalAccountID,
		accountName,
		accessCiphertext,
		refreshCiphertext,
		nullableString(keyID),
		nullableTimeValue(tokens.AccessExpiresAt),
		nullableTimeValue(tokens.RefreshExpiresAt),
		domain.ConnectionStatusActive,
		metadataJSON,
		now,
		now,
	).Scan(&returnedID)
	if err != nil {
		return nil, err
	}

	return r.GetConnection(ctx, tokens.TenantID, returnedID)
}

func (r *postgresPlatformRepo) GetConnection(ctx context.Context, tenantID, connectionID string) (*domain.PlatformConnection, error) {
	query := fmt.Sprintf(`
		SELECT %s FROM platform_connections
		WHERE tenant_id = $1 AND id = $2`, connectionColumns)

	conn, err := scanConnection(r.db.QueryRow(ctx, query, tenantID, connectionID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrConnectionNotFound
		}
		return nil, err
	}
	return conn, nil
}

func (r *postgresPlatformRepo) GetConnectionByExternalAccount(ctx context.Context, tenantID, platform, externalAccountID string) (*domain.PlatformConnection, error) {
	query := fmt.Sprintf(`
		SELECT %s FROM platform_connections
		WHERE tenant_id = $1 AND platform = $2 AND external_account_id = $3`, connectionColumns)

	conn, err := scanConnection(r.db.QueryRow(ctx, query, tenantID, platform, externalAccountID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrConnectionNotFound
		}
		return nil, err
	}
	return conn, nil
}

func (r *postgresPlatformRepo) GetConnectionTokens(ctx context.Context, tenantID, connectionID string) (*domain.StoredConnectionTokens, error) {
	query := `
		SELECT id, tenant_id, platform, external_account_id,
			access_token_ciphertext, refresh_token_ciphertext, credential_key_id,
			access_token, refresh_token,
			token_expires_at, refresh_expires_at, status, metadata, xmin::text, COALESCE(tiktok_shop_seller_id,'')
		FROM platform_connections
		WHERE tenant_id = $1 AND id = $2`

	tokens, err := r.scanConnectionTokens(r.db.QueryRow(ctx, query, tenantID, connectionID))
	if err != nil {
		return nil, err
	}
	return r.resolveShopGrant(ctx, r.db, tokens)
}

func (r *postgresPlatformRepo) GetConnectionTokensByOpenID(ctx context.Context, platform, openID string) (*domain.StoredConnectionTokens, error) {
	query := `
		SELECT id, tenant_id, platform, external_account_id,
			access_token_ciphertext, refresh_token_ciphertext, credential_key_id,
			access_token, refresh_token,
			token_expires_at, refresh_expires_at, status, metadata, xmin::text, COALESCE(tiktok_shop_seller_id,'')
		FROM platform_connections
		WHERE platform = $1 AND external_account_id = $2 AND status = $3
		ORDER BY updated_at DESC
		LIMIT 2`

	rows, err := r.db.Query(ctx, query, platform, openID, domain.ConnectionStatusActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var matches []*domain.StoredConnectionTokens
	for rows.Next() {
		tokens, scanErr := r.scanConnectionTokens(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		matches = append(matches, tokens)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch len(matches) {
	case 0:
		return nil, domain.ErrConnectionNotFound
	case 1:
		rows.Close()
		return r.resolveShopGrant(ctx, r.db, matches[0])
	default:
		return nil, domain.ErrConnectionAmbiguous
	}
}

func (r *postgresPlatformRepo) UpdateConnectionTokens(ctx context.Context, connectionID string, tokens *domain.StoredConnectionTokens, status string) error {
	if tokens != nil && tokens.Platform == domain.PlatformTikTokShop {
		return domain.ErrValidation
	}
	return r.updateConnectionTokens(ctx, r.db, connectionID, tokens, status)
}

func (r *postgresPlatformRepo) updateConnectionTokens(ctx context.Context, queryer connectionTokenQueryer, connectionID string, tokens *domain.StoredConnectionTokens, status string) error {
	if tokens == nil || tokens.ConnectionID != connectionID || tokens.TenantID == "" || tokens.Platform == "" || tokens.ExternalAccountID == "" || tokens.Revision == "" {
		return domain.ErrConnectionNotFound
	}
	accessCiphertext, refreshCiphertext, keyID, err := r.encryptTokens(tokens.TenantID, tokens.Platform, tokens.ExternalAccountID, tokens.AccessToken, tokens.RefreshToken)
	if err != nil {
		return err
	}
	scopes := splitConnectionScopes(tokens.Scope)
	scopesJSON, err := json.Marshal(scopes)
	if err != nil {
		return err
	}
	// PostgreSQL xmin is an opaque row version here. An OAuth reconnection,
	// revocation or competing refresh invalidates this snapshot atomically.
	err = queryer.QueryRow(ctx, `
  UPDATE platform_connections
  SET access_token = NULL, refresh_token = NULL,
      access_token_ciphertext = $2, refresh_token_ciphertext = $3,
      credential_key_id = $4, credential_version = 1,
      token_expires_at = $5, refresh_expires_at = $6, status = $7, updated_at = $8,
      metadata = metadata || jsonb_build_object('scopes', $13::jsonb, 'scope', $14::text)
  WHERE id = $1 AND tenant_id = $9 AND platform = $10 AND external_account_id = $11
    AND xmin::text = $12 AND status <> 'disconnected'
  RETURNING xmin::text`,
		connectionID, accessCiphertext, refreshCiphertext, nullableString(keyID),
		nullableTimeValue(tokens.AccessExpiresAt), nullableTimeValue(tokens.RefreshExpiresAt),
		status, time.Now().UTC(), tokens.TenantID, tokens.Platform, tokens.ExternalAccountID,
		tokens.Revision, scopesJSON, strings.Join(scopes, ","),
	).Scan(&tokens.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrConnectionNotFound
	}
	if err != nil {
		return err
	}
	tokens.Status, tokens.Scope = status, strings.Join(scopes, " ")
	return nil
}

func (r *postgresPlatformRepo) MarkConnectionDisconnected(ctx context.Context, tenantID, connectionID string) error {
	return r.disconnectConnection(ctx, tenantID, connectionID)
}

func (r *postgresPlatformRepo) ListConnections(ctx context.Context, tenantID, platform string) ([]*domain.PlatformConnection, error) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	query := fmt.Sprintf(`SELECT %s FROM platform_connections WHERE tenant_id = $1`, connectionColumns)
	args := []any{tenantID}
	if platform != "" {
		query += " AND platform = $2"
		args = append(args, platform)
	}
	query += " ORDER BY updated_at DESC"

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var connections []*domain.PlatformConnection
	for rows.Next() {
		conn, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		connections = append(connections, conn)
	}
	return connections, rows.Err()
}

func (r *postgresPlatformRepo) ResolveWebhookEventOwnership(
	ctx context.Context,
	platform,
	externalAccountID string,
) (*domain.WebhookEventOwnership, error) {
	rows, err := r.db.Query(ctx, `
		SELECT tenant_id, id
		FROM platform_connections
		WHERE platform = $1 AND external_account_id = $2 AND status = $3
		ORDER BY updated_at DESC
		LIMIT 2`,
		strings.ToLower(strings.TrimSpace(platform)),
		strings.TrimSpace(externalAccountID),
		domain.ConnectionStatusActive,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	owners := make([]domain.WebhookEventOwnership, 0, 2)
	for rows.Next() {
		var owner domain.WebhookEventOwnership
		if err := rows.Scan(&owner.TenantID, &owner.PlatformConnectionID); err != nil {
			return nil, err
		}
		owners = append(owners, owner)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	switch len(owners) {
	case 0:
		return nil, domain.ErrConnectionNotFound
	case 1:
		return &owners[0], nil
	default:
		return nil, domain.ErrConnectionAmbiguous
	}
}
