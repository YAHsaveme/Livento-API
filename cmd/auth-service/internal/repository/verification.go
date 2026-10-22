package repository

import (
	"context"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

func (r *postgresAuthRepo) IssueVerification(ctx context.Context, userID, email, hash string) (bool, error) {
	tag, err := r.db.Exec(ctx, `INSERT INTO account_email_verifications(user_id,email,token_hash,expires_at)
 SELECT id,email,$3,CURRENT_TIMESTAMP+interval '10 minutes' FROM users WHERE id=$1 AND email=$2 AND is_active AND email_verified_at IS NULL
 ON CONFLICT(user_id) DO UPDATE SET email=excluded.email,token_hash=excluded.token_hash,
  attempts=0,sent_at=CURRENT_TIMESTAMP,expires_at=excluded.expires_at
 WHERE account_email_verifications.sent_at <= CURRENT_TIMESTAMP-interval '60 seconds'`, userID, email, hash)
	return tag.RowsAffected() == 1, err
}
func (r *postgresAuthRepo) ConsumeVerification(ctx context.Context, userID, email, hash string) (bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var stored, issuedEmail string
	var attempts int
	var expires time.Time
	err = tx.QueryRow(ctx, `SELECT token_hash,email,attempts,expires_at FROM account_email_verifications WHERE user_id=$1 FOR UPDATE`, userID).Scan(&stored, &issuedEmail, &attempts, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if attempts >= 5 || !expires.After(time.Now()) || issuedEmail != email {
		return false, nil
	}
	if subtle.ConstantTimeCompare([]byte(stored), []byte(hash)) != 1 {
		_, err = tx.Exec(ctx, `UPDATE account_email_verifications SET attempts=attempts+1 WHERE user_id=$1`, userID)
		if err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	}
	tag, err := tx.Exec(ctx, `UPDATE users SET email_verified_at=CURRENT_TIMESTAMP,updated_at=CURRENT_TIMESTAMP WHERE id=$1 AND email=$2 AND is_active`, userID, email)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	if _, err = tx.Exec(ctx, `DELETE FROM account_email_verifications WHERE user_id=$1`, userID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
func (r *postgresAuthRepo) AcceptLegal(ctx context.Context, userID, version string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE users SET legal_version=$2,updated_at=CURRENT_TIMESTAMP WHERE id=$1 AND is_active`, userID, version)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("account unavailable")
	}
	if _, err = tx.Exec(ctx, `INSERT INTO account_legal_consents(user_id,version) VALUES($1,$2) ON CONFLICT DO NOTHING`, userID, version); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
func (r *postgresAuthRepo) VerifyGoogleEmail(ctx context.Context, userID, email string) error {
	tag, err := r.db.Exec(ctx, `UPDATE users SET email_verified_at=COALESCE(email_verified_at,CURRENT_TIMESTAMP),updated_at=CURRENT_TIMESTAMP WHERE id=$1 AND email=$2 AND is_active`, userID, email)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("account unavailable")
	}
	return nil
}
