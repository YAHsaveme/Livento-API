package repository

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func (r *PostgresRepository) ContactProfile(ctx context.Context, user string, in *domain.ContactInput) (*domain.ContactProfile, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var active bool
	if err = tx.QueryRow(ctx, `SELECT is_active FROM users WHERE id=$1 FOR SHARE`, user).Scan(&active); errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrForbidden
	}
	if err != nil {
		return nil, err
	}
	if !active {
		return nil, domain.ErrForbidden
	}
	if _, err = tx.Exec(ctx, `INSERT INTO customer_contact_profiles(user_id) VALUES($1) ON CONFLICT DO NOTHING`, user); err != nil {
		return nil, err
	}
	out := &domain.ContactProfile{UserID: user}
	err = tx.QueryRow(ctx, `SELECT phone_e164,phone_verified_at,survey_email_consent,survey_phone_consent,consent_updated_at,created_at,updated_at FROM customer_contact_profiles WHERE user_id=$1 FOR UPDATE`, user).Scan(&out.Phone, &out.PhoneVerifiedAt, &out.EmailConsent, &out.PhoneConsent, &out.ConsentUpdatedAt, &out.CreatedAt, &out.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if in != nil {
		// There is no phone verification flow yet. Preserve a verified number; never
		// create verification evidence or enable the survey phone channel implicitly.
		same := in.Phone == nil && out.Phone == nil || in.Phone != nil && out.Phone != nil && *in.Phone == *out.Phone
		if !same || (in.PhoneConsent == "opted_in" && out.PhoneVerifiedAt == nil) {
			return nil, domain.ErrPhoneVerificationRequired
		}
		err = tx.QueryRow(ctx, `UPDATE customer_contact_profiles SET survey_email_consent=$2,survey_phone_consent=$3,consent_updated_at=CASE WHEN survey_email_consent<>$2 OR survey_phone_consent<>$3 THEN now() ELSE consent_updated_at END WHERE user_id=$1 RETURNING consent_updated_at,updated_at`, user, in.EmailConsent, in.PhoneConsent).Scan(&out.ConsentUpdatedAt, &out.UpdatedAt)
		if err != nil {
			return nil, err
		}
		out.ContactInput = *in
	}
	return out, tx.Commit(ctx)
}
