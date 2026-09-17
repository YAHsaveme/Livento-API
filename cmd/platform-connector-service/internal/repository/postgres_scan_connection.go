package repository

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"strings"
	"time"
	"unicode"
)

func scanConnection(row scannable) (*domain.PlatformConnection, error) {
	var conn domain.PlatformConnection
	var tokenExpires, refreshExpires sql.NullTime
	var metadataJSON []byte

	err := row.Scan(
		&conn.ID,
		&conn.TenantID,
		&conn.Platform,
		&conn.ExternalAccountID,
		&conn.AccountName,
		&conn.Status,
		&tokenExpires,
		&refreshExpires,
		&metadataJSON,
		&conn.CreatedAt,
		&conn.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	conn.TokenExpiresAt = timePtr(tokenExpires)
	conn.RefreshExpiresAt = timePtr(refreshExpires)
	conn.Metadata, err = unmarshalJSON(metadataJSON)
	if err != nil {
		return nil, err
	}
	return &conn, nil
}

func (r *postgresPlatformRepo) scanConnectionTokens(row scannable) (*domain.StoredConnectionTokens, error) {
	var tokens domain.StoredConnectionTokens
	var accessCiphertext, refreshCiphertext []byte
	var credentialKeyID, accessToken, refreshToken sql.NullString
	var accessExpires, refreshExpires sql.NullTime
	var metadataJSON []byte

	err := row.Scan(
		&tokens.ConnectionID,
		&tokens.TenantID,
		&tokens.Platform,
		&tokens.ExternalAccountID,
		&accessCiphertext,
		&refreshCiphertext,
		&credentialKeyID,
		&accessToken,
		&refreshToken,
		&accessExpires,
		&refreshExpires,
		&tokens.Status,
		&metadataJSON,
		&tokens.Revision,
		&tokens.ShopGrantID,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrConnectionNotFound
		}
		return nil, err
	}

	metadata, err := unmarshalJSON(metadataJSON)
	if err != nil {
		return nil, err
	}
	var scopes []string
	if items, ok := metadata["scopes"].([]any); ok {
		for _, value := range items {
			if scope, ok := value.(string); ok {
				scopes = append(scopes, splitConnectionScopes(scope)...)
			}
		}
	} else if raw, ok := metadata["scope"].(string); ok {
		scopes = splitConnectionScopes(raw)
	}
	tokens.Scope = strings.Join(scopes, " ")
	tokens.ShopSellerOpenID, _ = metadata["seller_open_id"].(string)
	if len(accessCiphertext) > 0 {
		if r.keyring == nil {
			return nil, domain.ErrCredentialEncryption
		}
		tokens.AccessToken, err = r.keyring.Decrypt(
			accessCiphertext,
			credentialKeyID.String,
			credentialAAD(tokens.TenantID, tokens.Platform, tokens.ExternalAccountID, "access"),
		)
		if err != nil {
			return nil, fmt.Errorf("decrypt access token: %w", err)
		}
	} else {
		tokens.AccessToken = accessToken.String
	}
	if len(refreshCiphertext) > 0 {
		if r.keyring == nil {
			return nil, domain.ErrCredentialEncryption
		}
		tokens.RefreshToken, err = r.keyring.Decrypt(
			refreshCiphertext,
			credentialKeyID.String,
			credentialAAD(tokens.TenantID, tokens.Platform, tokens.ExternalAccountID, "refresh"),
		)
		if err != nil {
			return nil, fmt.Errorf("decrypt refresh token: %w", err)
		}
	} else {
		tokens.RefreshToken = refreshToken.String
	}
	if accessExpires.Valid {
		tokens.AccessExpiresAt = accessExpires.Time.UTC()
	}
	if refreshExpires.Valid {
		tokens.RefreshExpiresAt = refreshExpires.Time.UTC()
	}
	return &tokens, nil
}

func (r *postgresPlatformRepo) encryptTokens(tenantID, platform, externalAccountID, accessToken, refreshToken string) ([]byte, []byte, string, error) {
	if accessToken == "" && refreshToken == "" {
		return nil, nil, "", nil
	}
	if r.keyring == nil || !r.keyring.Configured() {
		return nil, nil, "", domain.ErrCredentialEncryption
	}
	accessCiphertext, accessKeyID, err := r.keyring.Encrypt(
		accessToken,
		credentialAAD(tenantID, platform, externalAccountID, "access"),
	)
	if err != nil {
		return nil, nil, "", fmt.Errorf("encrypt access token: %w", err)
	}
	refreshCiphertext, refreshKeyID, err := r.keyring.Encrypt(
		refreshToken,
		credentialAAD(tenantID, platform, externalAccountID, "refresh"),
	)
	if err != nil {
		return nil, nil, "", fmt.Errorf("encrypt refresh token: %w", err)
	}
	keyID := accessKeyID
	if keyID == "" {
		keyID = refreshKeyID
	}
	if accessKeyID != "" && refreshKeyID != "" && accessKeyID != refreshKeyID {
		return nil, nil, "", errors.New("platform credential tokens were encrypted with different keys")
	}
	return accessCiphertext, refreshCiphertext, keyID, nil
}

func credentialAAD(tenantID, platform, externalAccountID, kind string) []byte {
	return []byte(strings.Join([]string{
		strings.TrimSpace(tenantID),
		strings.ToLower(strings.TrimSpace(platform)),
		strings.TrimSpace(externalAccountID),
		kind,
	}, "|"))
}

func scanTradeOrder(row scannable) (*domain.TradeOrder, error) {
	var order domain.TradeOrder
	var tenantID, connectionID, tradeOrderID sql.NullString
	var fulfilledAt sql.NullTime
	var metadataJSON []byte

	err := row.Scan(
		&order.ID,
		&tenantID,
		&order.Platform,
		&connectionID,
		&order.InternalOrderID,
		&tradeOrderID,
		&order.Status,
		&order.IsSandbox,
		&metadataJSON,
		&fulfilledAt,
		&order.CreatedAt,
		&order.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrOrderNotFound
		}
		return nil, err
	}

	order.TenantID = tenantID.String
	order.ConnectionID = connectionID.String
	order.TradeOrderID = tradeOrderID.String
	order.FulfilledAt = timePtr(fulfilledAt)
	order.Metadata, err = unmarshalJSON(metadataJSON)
	if err != nil {
		return nil, err
	}
	return &order, nil
}

func marshalJSON(v map[string]any) ([]byte, error) {
	if len(v) == 0 {
		return []byte("{}"), nil
	}
	return json.Marshal(v)
}

func unmarshalJSON(raw []byte) (map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func nullableString(value string) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

func nullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC()
}

func nullableTimeValue(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.UTC()
}

func timePtr(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	t := value.Time.UTC()
	return &t
}

func splitConnectionScopes(value string) []string {
	fields := strings.FieldsFunc(value, func(char rune) bool { return char == ',' || unicode.IsSpace(char) })
	scopes := make([]string, 0, len(fields))
	seen := map[string]bool{}
	for _, scope := range fields {
		if !seen[scope] {
			scopes = append(scopes, scope)
			seen[scope] = true
		}
	}
	return scopes
}
