package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresAvatarChromaResolver reads avatar_catalog.chroma_key, a column owned by the avatar catalog.
type PostgresAvatarChromaResolver struct {
	db *pgxpool.Pool
}

func NewPostgresAvatarChromaResolver(db *pgxpool.Pool) *PostgresAvatarChromaResolver {
	return &PostgresAvatarChromaResolver{db: db}
}

// ChromaKey returns "" when the avatar has no key or is not visible to the tenant (a platform row or the tenant's own).
// Status and plan are deliberately not checked: they gate choosing an avatar, and a session that already has one keeps it.
func (r *PostgresAvatarChromaResolver) ChromaKey(ctx context.Context, tenantID, avatarCatalogID string) (string, error) {
	var key *string
	err := r.db.QueryRow(ctx, `
		SELECT chroma_key
		FROM avatar_catalog
		WHERE id = $1::uuid AND (owner_tenant_id IS NULL OR owner_tenant_id = $2::uuid)`,
		avatarCatalogID, tenantID).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read avatar chroma key: %w", err)
	}
	if key == nil {
		return "", nil
	}
	return *key, nil
}
