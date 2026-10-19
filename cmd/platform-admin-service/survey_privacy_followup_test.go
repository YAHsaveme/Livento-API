package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSurveyPrivacyMigration61Contract(t *testing.T) {
	for _, name := range []string{"000069_platform_admin_survey_channel_privacy.up.sql", "000069_platform_admin_survey_channel_privacy.down.sql"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		sql := string(raw)
		for _, required := range []string{
			"NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)",
			"WITH (security_barrier = true)",
			"GRANT CREATE ON SCHEMA public TO %I",
			"REVOKE CREATE ON SCHEMA public FROM %I",
			"REVOKE %I FROM %I",
		} {
			if !strings.Contains(sql, required) {
				t.Errorf("%s missing security contract %q", name, required)
			}
		}
		for _, forbidden := range []string{"GRANT ALL", "CASCADE", "DROP TABLE", "DROP ROLE", "TRUNCATE", "DELETE FROM"} {
			if strings.Contains(sql, forbidden) {
				t.Errorf("%s contains unsafe operation %s", name, forbidden)
			}
		}
	}
	up, _ := os.ReadFile(filepath.Join("..", "..", "migrations", "000069_platform_admin_survey_channel_privacy.up.sql"))
	if !strings.Contains(string(up), "c.phone_verified_at IS NOT NULL") {
		t.Fatal("migration 69 must require verified phone for phone survey rows")
	}
}

func TestAdminOverviewSurveyPhoneEligibleRequiresVerifiedPhone(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	verified := "93000000-0000-4000-8000-000000000901"
	unverified := "93000000-0000-4000-8000-000000000902"
	ids := []string{verified, unverified}
	defer func() {
		_, _ = admin.Exec(ctx, `DELETE FROM customer_contact_profiles WHERE user_id=ANY($1::uuid[])`, ids)
		_, _ = admin.Exec(ctx, `DELETE FROM users WHERE id=ANY($1::uuid[])`, ids)
	}()
	now := time.Now().UTC().Truncate(time.Second)
	q := businessQuery{From: now.Add(-24 * time.Hour), To: now, Bucket: "day", Limit: 25}
	baseline, err := repo.AdminOverview(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, email string }{{verified, "overview-verified@invalid.test"}, {unverified, "overview-unverified@invalid.test"}} {
		execSQL(t, admin, `INSERT INTO users(id,email,password_hash,is_active,created_at) VALUES ($1,$2,'fixture',true,$3)`, row.id, row.email, now.Add(-time.Hour))
	}
	execSQL(t, admin, `INSERT INTO customer_contact_profiles(user_id,phone_e164,phone_verified_at,survey_email_consent,survey_phone_consent) VALUES
		($1,'+84930000001',$3,'opted_in','opted_in'),
		($2,'+84930000002',NULL,'opted_in','opted_in')`, verified, unverified, now.Add(-30*time.Minute))
	result, err := repo.AdminOverview(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if result.SurveyPhoneEligible != baseline.SurveyPhoneEligible+1 {
		t.Fatalf("phone survey summary must add only the verified opted-in phone: before=%d after=%d", baseline.SurveyPhoneEligible, result.SurveyPhoneEligible)
	}
}

func TestSurveyDualConsentRemainsChannelMinimizedAtRepository(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	user := "93000000-0000-4000-8000-000000000903"
	defer func() {
		_, _ = admin.Exec(ctx, `DELETE FROM customer_contact_profiles WHERE user_id=$1`, user)
		_, _ = admin.Exec(ctx, `DELETE FROM users WHERE id=$1`, user)
	}()
	now := time.Now().UTC().Truncate(time.Second)
	execSQL(t, admin, `INSERT INTO users(id,email,password_hash,is_active,created_at) VALUES ($1,'dual-consent@invalid.test','fixture',true,$2)`, user, now.Add(-time.Hour))
	execSQL(t, admin, `INSERT INTO customer_contact_profiles(user_id,phone_e164,phone_verified_at,survey_email_consent,survey_phone_consent) VALUES ($1,'+84930000003',$2,'opted_in','opted_in')`, user, now.Add(-30*time.Minute))
	for _, tc := range []struct {
		channel   string
		wantEmail bool
		wantPhone bool
	}{{"email", true, false}, {"phone", false, true}} {
		page, err := repo.AdminSurveyCandidates(ctx, surveyQuery{From: now.Add(-24 * time.Hour), To: now, Channel: tc.channel, Cohort: "new_customer", Limit: 25})
		if err != nil {
			t.Fatal(err)
		}
		var found *SurveyContact
		for i := range page.Items {
			if page.Items[i].UserID == user {
				found = &page.Items[i]
				break
			}
		}
		if found == nil {
			t.Fatalf("dual-consent user missing from %s cohort", tc.channel)
		}
		if (found.EmailMasked != nil) != tc.wantEmail || (found.PhoneMasked != nil) != tc.wantPhone {
			t.Fatalf("%s cohort leaked opposite contact: email=%v phone=%v", tc.channel, found.EmailMasked, found.PhoneMasked)
		}
	}
}
