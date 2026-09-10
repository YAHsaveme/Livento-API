package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/credential"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type postgresBroadcastDestinationRepository struct {
	db      *pgxpool.Pool
	keyring *credential.Keyring
}

func NewPostgresBroadcastDestinationRepository(db *pgxpool.Pool, keyring *credential.Keyring) domain.BroadcastDestinationRepository {
	return &postgresBroadcastDestinationRepository{db: db, keyring: keyring}
}

func (r *postgresBroadcastDestinationRepository) CreateBroadcastDestination(
	ctx context.Context,
	destination domain.BroadcastDestination,
	plaintextURL string,
) (*domain.BroadcastDestination, error) {
	if r.keyring == nil || !r.keyring.Configured() {
		return nil, domain.ErrCredentialEncryption
	}
	ciphertext, keyID, err := r.keyring.Encrypt(
		plaintextURL,
		broadcastDestinationAAD(destination.TenantID, destination.Platform, destination.ID),
	)
	if err != nil {
		return nil, fmt.Errorf("encrypt broadcast destination: %w", err)
	}

	query := `
		INSERT INTO platform_broadcast_destinations (
			id, tenant_id, platform, name, status, destination_ciphertext,
			credential_key_id, credential_version, redacted_url, created_by,
			created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, 'active', $5, $6, 1, $7, $8, $9, $9)
		RETURNING id, tenant_id, platform, name, status, redacted_url, created_by,
			created_at, updated_at, deleted_at`

	return scanBroadcastDestination(r.db.QueryRow(ctx, query,
		destination.ID,
		destination.TenantID,
		destination.Platform,
		destination.Name,
		ciphertext,
		keyID,
		destination.RedactedURL,
		destination.CreatedBy,
		time.Now().UTC(),
	))
}

func (r *postgresBroadcastDestinationRepository) ListBroadcastDestinations(
	ctx context.Context,
	tenantID,
	platform string,
) ([]domain.BroadcastDestination, error) {
	query := `
		SELECT id, tenant_id, platform, name, status, redacted_url, created_by,
			created_at, updated_at, deleted_at
		FROM platform_broadcast_destinations
		WHERE tenant_id = $1 AND deleted_at IS NULL`
	args := []any{tenantID}
	if platform = strings.TrimSpace(platform); platform != "" {
		query += " AND platform = $2"
		args = append(args, platform)
	}
	query += " ORDER BY updated_at DESC"

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]domain.BroadcastDestination, 0)
	for rows.Next() {
		item, err := scanBroadcastDestination(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}
	return items, rows.Err()
}

func (r *postgresBroadcastDestinationRepository) DisableBroadcastDestination(
	ctx context.Context,
	tenantID,
	destinationID string,
) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE platform_broadcast_destinations
		SET status = 'disabled', deleted_at = $3
		WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL`,
		tenantID,
		destinationID,
		time.Now().UTC(),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrBroadcastDestinationNotFound
	}
	return nil
}

func (r *postgresBroadcastDestinationRepository) ResolveBroadcastDestinations(
	ctx context.Context,
	tenantID string,
	destinationIDs []string,
) ([]domain.ResolvedBroadcastDestination, error) {
	resolved := make([]domain.ResolvedBroadcastDestination, 0, len(destinationIDs))
	for _, destinationID := range destinationIDs {
		var platform, status, keyID string
		var ciphertext []byte
		err := r.db.QueryRow(ctx, `
			SELECT platform, status, destination_ciphertext, credential_key_id
			FROM platform_broadcast_destinations
			WHERE tenant_id = $1 AND id = $2 AND deleted_at IS NULL`,
			tenantID,
			destinationID,
		).Scan(&platform, &status, &ciphertext, &keyID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrBroadcastDestinationNotFound
		}
		if err != nil {
			return nil, err
		}
		if status != "active" {
			return nil, domain.ErrBroadcastDestinationDisabled
		}
		if r.keyring == nil {
			return nil, domain.ErrCredentialEncryption
		}
		plaintext, err := r.keyring.Decrypt(
			ciphertext,
			keyID,
			broadcastDestinationAAD(tenantID, platform, destinationID),
		)
		if err != nil {
			return nil, fmt.Errorf("decrypt broadcast destination: %w", err)
		}
		resolved = append(resolved, domain.ResolvedBroadcastDestination{
			ID:       destinationID,
			Platform: platform,
			URL:      plaintext,
		})
	}
	return resolved, nil
}

func scanBroadcastDestination(row scannable) (*domain.BroadcastDestination, error) {
	var item domain.BroadcastDestination
	var deletedAt sql.NullTime
	err := row.Scan(
		&item.ID,
		&item.TenantID,
		&item.Platform,
		&item.Name,
		&item.Status,
		&item.RedactedURL,
		&item.CreatedBy,
		&item.CreatedAt,
		&item.UpdatedAt,
		&deletedAt,
	)
	if err != nil {
		return nil, err
	}
	item.DeletedAt = timePtr(deletedAt)
	return &item, nil
}

func broadcastDestinationAAD(tenantID, platform, destinationID string) []byte {
	return []byte(strings.Join([]string{
		strings.TrimSpace(tenantID),
		strings.ToLower(strings.TrimSpace(platform)),
		strings.TrimSpace(destinationID),
		"broadcast-destination",
	}, "|"))
}
