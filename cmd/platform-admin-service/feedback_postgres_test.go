package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	feedbackViewName = "platform_admin_feedback_v1"
	surveyViewName   = "platform_admin_survey_eligible_v1"
)

func feedbackMigrationSQL(t *testing.T, suffix string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", "000066_platform_admin_feedback_views."+suffix+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestFeedbackProjectionMigrationContract(t *testing.T) {
	sql := feedbackMigrationSQL(t, "up")
	for _, fragment := range []string{
		"CREATE VIEW public.platform_admin_feedback_v1",
		"WITH (security_barrier = true)",
		"CREATE VIEW public.platform_admin_survey_eligible_v1",
		"GRANT SELECT (id, user_id, tenant_id, category, rating, message, allow_follow_up, status, source, created_at) ON public.customer_feedback TO %I', owner_role",
		"FROM public.platform_admin_customers_v1",
		"platform_admin_customer_memberships_v1",
		"survey_email_consent = 'opted_in'",
		"survey_phone_consent = 'opted_in'",
		"c.is_active",
		"channel",
		"GRANT SELECT ON public.%I TO %I', view_name, reader_role",
	} {
		if !strings.Contains(sql, fragment) {
			t.Errorf("missing %q", fragment)
		}
	}
	for _, forbidden := range []string{
		"FROM public.users", "JOIN public.users", "customer_contact_profiles", "support_messages",
		"customer_inquiries", "moderation_queue", "comment_inbox", "buyer", "viewer", "raw_ip", "ip_address",
		"password_hash", "google_id", "refresh_token", "SELECT *", "GRANT ALL",
		"GRANT SELECT ON public.customer_feedback TO",
	} {
		if strings.Contains(strings.ToLower(sql), strings.ToLower(forbidden)) {
			t.Errorf("forbidden migration input %q", forbidden)
		}
	}
}

func TestFeedbackSafeViewsAreRegisteredWithoutRawTables(t *testing.T) {
	for _, view := range []string{feedbackViewName, surveyViewName} {
		if !slices.Contains(safeViews, view) {
			t.Errorf("safe view absent: %s", view)
		}
	}
	for _, raw := range []string{"customer_feedback", "users", "customer_contact_profiles", "moderation_queue_items"} {
		if slices.Contains(safeViews, raw) {
			t.Errorf("raw table registered as safe: %s", raw)
		}
	}
}

func TestFeedbackRollbackIsScoped(t *testing.T) {
	sql := feedbackMigrationSQL(t, "down")
	if !strings.Contains(sql, "DROP VIEW IF EXISTS public."+feedbackViewName) {
		t.Fatal("rollback must use a scoped DROP VIEW statement")
	}
	for _, view := range []string{feedbackViewName, surveyViewName} {
		if !strings.Contains(sql, "public."+view) {
			t.Errorf("missing drop target for %s", view)
		}
	}
	if !strings.Contains(sql, "REVOKE SELECT (id, user_id, tenant_id, category, rating, message, allow_follow_up, status, source, created_at) ON public.customer_feedback") {
		t.Fatal("feedback source grant is not revoked")
	}
	for _, forbidden := range []string{"CASCADE", "DROP TABLE", "DROP ROLE", "TRUNCATE", "DELETE FROM"} {
		if strings.Contains(sql, forbidden) {
			t.Errorf("unsafe rollback: %s", forbidden)
		}
	}
}

func TestFeedbackRestrictedReaderCannotReadRawSources(t *testing.T) {
	repo, _ := testPGRepo(t)
	ctx := context.Background()
	for _, raw := range []string{"customer_feedback", "users", "customer_contact_profiles", "moderation_queue_items"} {
		if _, err := repo.read.Exec(ctx, "SELECT * FROM public."+raw+" LIMIT 1"); err == nil {
			t.Errorf("restricted reader unexpectedly read raw source %s", raw)
		}
	}
	for _, view := range []string{feedbackViewName, surveyViewName} {
		// Migration 76: the reader has the masked contact columns, never the raw ones.
		if _, err := repo.read.Exec(ctx, "SELECT user_id, full_name, email_masked, phone_masked FROM public."+view+" LIMIT 1"); err != nil {
			t.Errorf("restricted reader cannot read safe view %s: %v", view, err)
		}
	}
}

func TestFeedbackEligibilityPostgresSemantics(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	eligible := "90000000-0000-4000-8000-000000000901"
	unknown := "90000000-0000-4000-8000-000000000902"
	optedOut := "90000000-0000-4000-8000-000000000903"
	tenant := "90000000-0000-4000-8000-000000000990"

	defer func() {
		_, _ = admin.Exec(ctx, `DELETE FROM tenants WHERE id=$1`, tenant)
		_, _ = admin.Exec(ctx, `DELETE FROM users WHERE id IN ($1,$2,$3)`, eligible, unknown, optedOut)
	}()

	for _, row := range []struct {
		id, email string
	}{
		{eligible, "feedback-eligible@invalid.test"},
		{unknown, "feedback-unknown@invalid.test"},
		{optedOut, "feedback-optout@invalid.test"},
	} {
		execSQL(t, admin, `INSERT INTO users (id,email,password_hash,is_active) VALUES ($1,$2,'fixture',true)`, row.id, row.email)
	}
	execSQL(t, admin, `INSERT INTO tenants (id,name,slug,created_by) VALUES ($1,'Feedback Workspace','feedback-c4',$2)`, tenant, eligible)
	execSQL(t, admin, `INSERT INTO tenant_members (tenant_id,user_id,role) VALUES ($1,$2,'owner')`, tenant, eligible)
	execSQL(t, admin, `INSERT INTO customer_contact_profiles (user_id,phone_e164,phone_verified_at,survey_email_consent,survey_phone_consent) VALUES
		($1,'+84912345678',CURRENT_TIMESTAMP,'opted_in','opted_in'),
		($2,NULL,NULL,'unknown','unknown'),
		($3,'+84987654321',CURRENT_TIMESTAMP,'opted_out','opted_out')`, eligible, unknown, optedOut)
	execSQL(t, admin, `INSERT INTO customer_feedback (user_id,tenant_id,category,rating,message,allow_follow_up) VALUES ($1,$2,'product',1,'<script>alert(1)</script>',true)`, eligible, tenant)

	var message, email string
	var phone *string
	if err := repo.read.QueryRow(ctx, `SELECT message,email_masked,phone_masked FROM platform_admin_feedback_v1 WHERE user_id=$1`, eligible).Scan(&message, &email, &phone); err != nil {
		t.Fatal(err)
	}
	if message != "<script>alert(1)</script>" || email != *maskEmail("feedback-eligible@invalid.test") || phone == nil || *phone != *maskPhone("+84912345678") {
		t.Fatalf("feedback projection changed authored/safe customer data: message=%q email=%q phone=%v", message, email, phone)
	}

	var emailEligible, phoneEligible int
	if err := repo.read.QueryRow(ctx, `SELECT count(*) FROM platform_admin_survey_eligible_v1 WHERE user_id IN ($1,$2,$3) AND channel='email'`, eligible, unknown, optedOut).Scan(&emailEligible); err != nil {
		t.Fatal(err)
	}
	if err := repo.read.QueryRow(ctx, `SELECT count(*) FROM platform_admin_survey_eligible_v1 WHERE user_id IN ($1,$2,$3) AND channel='phone'`, eligible, unknown, optedOut).Scan(&phoneEligible); err != nil {
		t.Fatal(err)
	}
	if emailEligible != 1 || phoneEligible != 1 {
		t.Fatalf("survey eligibility must include only explicit opted-in contacts: email=%d phone=%d", emailEligible, phoneEligible)
	}
}

func TestFeedbackAuditRouteMigrationContract(t *testing.T) {
	upRaw, err := os.ReadFile(filepath.Join("..", "..", "migrations", "000067_platform_admin_feedback_routes_audit.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	up := string(upRaw)
	for _, fragment := range []string{"'feedback-summary'", "'feedback-list'", "interval '366 days'"} {
		if !strings.Contains(up, fragment) {
			t.Errorf("feedback audit migration missing %s", fragment)
		}
	}
	downRaw, err := os.ReadFile(filepath.Join("..", "..", "migrations", "000067_platform_admin_feedback_routes_audit.down.sql"))
	if err != nil {
		t.Fatal(err)
	}
	down := string(downRaw)
	for _, forbidden := range []string{"'feedback-summary'", "'feedback-list'"} {
		if strings.Contains(down, forbidden) {
			t.Errorf("rollback did not restore previous route allowlist: %s", forbidden)
		}
	}
	for _, retained := range []string{"'analytics-web'", "'analytics-studio'", "'analytics-realtime'", "'data-quality'"} {
		if !strings.Contains(down, retained) {
			t.Errorf("rollback dropped prior route %s", retained)
		}
	}
}

func TestFeedbackSummaryAndListPostgresSemantics(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	user := "91000000-0000-4000-8000-000000000901"
	tenant := "91000000-0000-4000-8000-000000000990"
	now := time.Now().UTC().Truncate(time.Second)
	firstAt, secondAt := now.Add(-2*time.Minute), now.Add(-time.Minute)

	defer func() {
		_, _ = admin.Exec(ctx, `DELETE FROM tenants WHERE id=$1`, tenant)
		_, _ = admin.Exec(ctx, `DELETE FROM users WHERE id=$1`, user)
	}()
	execSQL(t, admin, `INSERT INTO users (id,email,password_hash,full_name,is_active) VALUES ($1,'feedback-summary@invalid.test','fixture','Feedback User',true)`, user)
	execSQL(t, admin, `INSERT INTO tenants (id,name,slug,created_by) VALUES ($1,'Feedback Summary Workspace','feedback-c5',$2)`, tenant, user)
	execSQL(t, admin, `INSERT INTO tenant_members (tenant_id,user_id,role) VALUES ($1,$2,'owner')`, tenant, user)
	execSQL(t, admin, `INSERT INTO customer_contact_profiles (user_id,phone_e164,survey_email_consent,survey_phone_consent) VALUES ($1,'+84911111111','opted_in','opted_in')`, user)
	execSQL(t, admin, `INSERT INTO customer_feedback (user_id,tenant_id,category,rating,message,allow_follow_up,status,created_at) VALUES
		($1,$2,'product',1,'<script>alert(1)</script>',true,'new',$3),
		($1,$2,'usability',5,'Dễ dùng hơn sau cập nhật',false,'reviewed',$4)`, user, tenant, firstAt, secondAt)

	q := feedbackQuery{From: now.Add(-time.Hour), To: now.Add(time.Second), Bucket: "day", Limit: 1}
	summary, err := repo.AdminFeedbackSummary(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Availability != "available" || summary.Submissions == nil || *summary.Submissions != 2 || summary.UniqueCustomers == nil || *summary.UniqueCustomers != 1 || summary.AverageRating == nil || *summary.AverageRating != 3 || summary.FollowUpAllowed == nil || *summary.FollowUpAllowed != 1 || summary.NewUnresolved == nil || *summary.NewUnresolved != 1 {
		t.Fatalf("unexpected feedback summary: %+v", summary)
	}
	if len(summary.RatingDistribution) != 2 || len(summary.CategoryDistribution) != 2 || len(summary.SourceDistribution) != 1 || len(summary.Trend) != 1 || summary.Trend[0].Count != 2 {
		t.Fatalf("unexpected feedback distributions: %+v", summary)
	}

	rating := 1
	follow := true
	page, err := repo.AdminFeedbackList(ctx, feedbackQuery{From: q.From, To: q.To, Category: "product", Rating: &rating, FollowUp: &follow, Limit: 25})
	if err != nil {
		t.Fatal(err)
	}
	if page.Availability != "available" || page.Total == nil || *page.Total != 1 || len(page.Items) != 1 || page.Items[0].Message != "<script>alert(1)</script>" || *page.Items[0].EmailMasked != *maskEmail("feedback-summary@invalid.test") || len(page.Items[0].PlanSummary) != 0 {
		t.Fatalf("unexpected feedback page: %+v", page)
	}

	for _, a := range []auditRecord{
		{Subject: operatorSubject, Route: "feedback-summary", Outcome: "allowed", Query: &query{From: q.From, To: q.To, Limit: 1}},
		{Subject: operatorSubject, Route: "feedback-list", Outcome: "allowed", Query: &query{From: q.From, To: q.To, Limit: 25}},
	} {
		if err := repo.Audit(ctx, a); err != nil {
			t.Fatalf("feedback audit route rejected by DB constraint: %s: %v", a.Route, err)
		}
	}
}

func TestSurveyContactProjectionIsChannelScopedAndPhoneVerified(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	emailOnly := "92000000-0000-4000-8000-000000000901"
	phoneOnly := "92000000-0000-4000-8000-000000000902"
	unverifiedPhone := "92000000-0000-4000-8000-000000000903"
	ids := []string{emailOnly, phoneOnly, unverifiedPhone}
	defer func() {
		_, _ = admin.Exec(ctx, `DELETE FROM customer_contact_profiles WHERE user_id = ANY($1::uuid[])`, ids)
		_, _ = admin.Exec(ctx, `DELETE FROM users WHERE id = ANY($1::uuid[])`, ids)
	}()

	for _, row := range []struct{ id, email string }{
		{emailOnly, "survey-email-only@invalid.test"},
		{phoneOnly, "survey-phone-only@invalid.test"},
		{unverifiedPhone, "survey-unverified@invalid.test"},
	} {
		execSQL(t, admin, `INSERT INTO users (id,email,password_hash,is_active) VALUES ($1,$2,'fixture',true)`, row.id, row.email)
	}
	verifiedAt := time.Now().UTC().Add(-time.Hour)
	execSQL(t, admin, `INSERT INTO customer_contact_profiles (user_id,phone_e164,phone_verified_at,survey_email_consent,survey_phone_consent) VALUES
		($1,'+84920000001',$4,'opted_in','opted_out'),
		($2,'+84920000002',$4,'opted_out','opted_in'),
		($3,'+84920000003',NULL,'opted_out','opted_in')`, emailOnly, phoneOnly, unverifiedPhone, verifiedAt)

	var email, phone *string
	if err := repo.read.QueryRow(ctx, `SELECT email_masked,phone_masked FROM platform_admin_survey_eligible_v1 WHERE user_id=$1 AND channel='email'`, emailOnly).Scan(&email, &phone); err != nil {
		t.Fatal(err)
	}
	if email == nil || *email != *maskEmail("survey-email-only@invalid.test") || phone != nil {
		t.Fatalf("email channel leaked non-consented phone: email=%v phone=%v", email, phone)
	}

	email, phone = nil, nil
	if err := repo.read.QueryRow(ctx, `SELECT email_masked,phone_masked FROM platform_admin_survey_eligible_v1 WHERE user_id=$1 AND channel='phone'`, phoneOnly).Scan(&email, &phone); err != nil {
		t.Fatal(err)
	}
	if email != nil || phone == nil || *phone != *maskPhone("+84920000002") {
		t.Fatalf("phone channel leaked non-consented email: email=%v phone=%v", email, phone)
	}

	var unverified int
	if err := repo.read.QueryRow(ctx, `SELECT count(*) FROM platform_admin_survey_eligible_v1 WHERE user_id=$1 AND channel='phone'`, unverifiedPhone).Scan(&unverified); err != nil {
		t.Fatal(err)
	}
	if unverified != 0 {
		t.Fatalf("unverified phone entered survey cohort: %d", unverified)
	}
}
