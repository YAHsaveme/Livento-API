package repository_test

import (
	"context"
	"errors"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"testing"
)

func TestCustomerContactPostgresPrivateConsentAndVerification(t *testing.T) {
	f := inboxDB(t)
	ctx := context.Background()
	out, err := f.repo.ContactProfile(ctx, f.user, nil)
	if err != nil || out.Phone != nil || out.PhoneVerifiedAt != nil || out.EmailConsent != "unknown" || out.PhoneConsent != "unknown" {
		t.Fatalf("defaults %+v %v", out, err)
	}
	in := domain.ContactInput{EmailConsent: "opted_in", PhoneConsent: "opted_out"}
	out, err = f.repo.ContactProfile(ctx, f.user, &in)
	if err != nil || out.EmailConsent != "opted_in" {
		t.Fatalf("email %+v %v", out, err)
	}
	other, err := f.repo.ContactProfile(ctx, f.outsider, nil)
	if err != nil || other.EmailConsent != "unknown" {
		t.Fatalf("isolation %+v %v", other, err)
	}
	in.PhoneConsent = "opted_in"
	if _, err = f.repo.ContactProfile(ctx, f.user, &in); !errors.Is(err, domain.ErrPhoneVerificationRequired) {
		t.Fatalf("phone consent bypass %v", err)
	}
	phone := "+84901234567"
	in.Phone = &phone
	in.PhoneConsent = "unknown"
	if _, err = f.repo.ContactProfile(ctx, f.user, &in); !errors.Is(err, domain.ErrPhoneVerificationRequired) {
		t.Fatalf("phone mutation bypass %v", err)
	}
	var count int
	if err = f.db.QueryRow(ctx, `SELECT count(*) FROM platform_admin_survey_eligible_v1 WHERE user_id=$1 AND channel='phone'`, f.user).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unverified survey %d %v", count, err)
	}
	f.exec(t, `UPDATE users SET is_active=false WHERE id=$1`, f.user)
	if _, err = f.repo.ContactProfile(ctx, f.user, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("disabled %v", err)
	}
}
