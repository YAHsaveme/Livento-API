package repository

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/auth-service/internal/domain"
)

type postgresAuthRepo struct {
	db *pgxpool.Pool
}

// NewPostgresAuthRepo creates a new postgres-backed user repository.
func NewPostgresAuthRepo(db *pgxpool.Pool) domain.UserRepository {
	return &postgresAuthRepo{db: db}
}

func (r *postgresAuthRepo) CreateUser(ctx context.Context, user *domain.User) error {
	query := `
		INSERT INTO users (email, password_hash, google_id, full_name, is_active, created_at, updated_at, email_verified_at, legal_version, pending_workspace_name)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, ''))
		RETURNING id`

	now := time.Now().UTC()
	user.CreatedAt = now
	user.UpdatedAt = now
	user.IsActive = true

	var passwordHash *string
	if user.PasswordHash != "" {
		passwordHash = &user.PasswordHash
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, query,
		user.Email, passwordHash, user.GoogleID, user.FullName, user.IsActive,
		user.CreatedAt, user.UpdatedAt, user.EmailVerifiedAt, user.LegalVersion, user.PendingWorkspaceName,
	).Scan(&user.ID)
	if err != nil {
		return err
	}
	if user.LegalVersion != "" {
		if _, err = tx.Exec(ctx, `INSERT INTO account_legal_consents(user_id,version) VALUES($1,$2)`, user.ID, user.LegalVersion); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (r *postgresAuthRepo) GetUserByEmail(ctx context.Context, email string) (*domain.User, error) {
	query := `
		SELECT id, email, password_hash, google_id, full_name, is_active, created_at, updated_at, email_verified_at, legal_version, COALESCE(pending_workspace_name, '')
		FROM users
		WHERE email = $1`

	user := &domain.User{}
	var passwordHash *string
	err := r.db.QueryRow(ctx, query, email).Scan(
		&user.ID, &user.Email, &passwordHash, &user.GoogleID,
		&user.FullName, &user.IsActive,
		&user.CreatedAt, &user.UpdatedAt, &user.EmailVerifiedAt, &user.LegalVersion, &user.PendingWorkspaceName,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil // not found → return nil, nil (usecase handles)
		}
		return nil, err
	}
	if passwordHash != nil {
		user.PasswordHash = *passwordHash
	}
	return user, nil
}

func (r *postgresAuthRepo) GetUserByGoogleID(ctx context.Context, googleID string) (*domain.User, error) {
	query := `
		SELECT id, email, password_hash, google_id, full_name, is_active, created_at, updated_at, email_verified_at, legal_version, COALESCE(pending_workspace_name, '')
		FROM users
		WHERE google_id = $1`

	user := &domain.User{}
	var passwordHash *string
	err := r.db.QueryRow(ctx, query, googleID).Scan(
		&user.ID, &user.Email, &passwordHash, &user.GoogleID,
		&user.FullName, &user.IsActive,
		&user.CreatedAt, &user.UpdatedAt, &user.EmailVerifiedAt, &user.LegalVersion, &user.PendingWorkspaceName,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if passwordHash != nil {
		user.PasswordHash = *passwordHash
	}
	return user, nil
}

func (r *postgresAuthRepo) GetUserByID(ctx context.Context, id string) (*domain.User, error) {
	query := `
		SELECT id, email, password_hash, google_id, full_name, is_active, created_at, updated_at, email_verified_at, legal_version, COALESCE(pending_workspace_name, '')
		FROM users
		WHERE id = $1`

	user := &domain.User{}
	var passwordHash *string
	err := r.db.QueryRow(ctx, query, id).Scan(
		&user.ID, &user.Email, &passwordHash, &user.GoogleID,
		&user.FullName, &user.IsActive,
		&user.CreatedAt, &user.UpdatedAt, &user.EmailVerifiedAt, &user.LegalVersion, &user.PendingWorkspaceName,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if passwordHash != nil {
		user.PasswordHash = *passwordHash
	}
	return user, nil
}

func (r *postgresAuthRepo) ListWorkspaceAccess(ctx context.Context, userID string) ([]domain.WorkspaceAccess, error) {
	rows, err := r.db.Query(ctx, `
		SELECT tenant_id, role
		FROM tenant_members
		WHERE user_id = $1
		ORDER BY joined_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	access := make([]domain.WorkspaceAccess, 0)
	for rows.Next() {
		var item domain.WorkspaceAccess
		if err := rows.Scan(&item.TenantID, &item.Role); err != nil {
			return nil, err
		}
		access = append(access, item)
	}
	return access, rows.Err()
}

func (r *postgresAuthRepo) UpdatePasswordIf(ctx context.Context, id string, oldHash, newHash string) (bool, error) {
	tag, err := r.db.Exec(ctx, `UPDATE users SET password_hash = $1, updated_at = $2 WHERE id = $3 AND password_hash = $4`,
		newHash, time.Now().UTC(), id, oldHash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (r *postgresAuthRepo) UpdateFullName(ctx context.Context, id string, fullName string) error {
	cmdTag, err := r.db.Exec(ctx, `UPDATE users SET full_name = $1, updated_at = $2 WHERE id = $3`, fullName, time.Now().UTC(), id)
	if err != nil {
		return err
	}
	if cmdTag.RowsAffected() == 0 {
		return errors.New("user not found or name not updated")
	}
	return nil
}

func (r *postgresAuthRepo) UpdatePassword(ctx context.Context, id string, newPasswordHash string) error {
	query := `
		UPDATE users
		SET password_hash = $1, updated_at = $2
		WHERE id = $3`

	now := time.Now().UTC()
	cmdTag, err := r.db.Exec(ctx, query, newPasswordHash, now, id)
	if err != nil {
		return err
	}

	if cmdTag.RowsAffected() == 0 {
		return errors.New("user not found or password not updated")
	}

	return nil
}
