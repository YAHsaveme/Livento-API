package main

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Migration 76: the restricted reader never sees a raw contact; the audit login reaches one only through the
// reveal function and only with fresh authorized evidence for that exact customer and channel.
func TestContactIsolationPostgres(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	user := uuid.NewString()
	email := "Isolation." + user[:8] + "@example-mail.test"
	phone := "+84901234567"
	if _, err := admin.Exec(ctx, `INSERT INTO users(id,email,password_hash,full_name,created_at) VALUES($1,$2,'ISOLATION_HASH','Isolation Person',now()-interval '1 hour')`, user, email); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO customer_contact_profiles(user_id,phone_e164) VALUES($1,$2)`, user, phone); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, `DELETE FROM customer_contact_profiles WHERE user_id=$1`, user)
		_, _ = admin.Exec(ctx, `DELETE FROM users WHERE id=$1`, user)
	})

	// The reader has no door to the raw columns, directly or through any other expression.
	for _, sql := range []string{
		`SELECT email FROM public.platform_admin_customers_v1`,
		`SELECT phone_e164 FROM public.platform_admin_customers_v1`,
		`SELECT c.* FROM public.platform_admin_customers_v1 c`,
		`SELECT email FROM public.platform_admin_feedback_v1`,
		`SELECT phone_e164 FROM public.platform_admin_feedback_v1`,
		`SELECT email FROM public.platform_admin_survey_eligible_v1`,
		`SELECT phone_e164 FROM public.platform_admin_survey_eligible_v1`,
		`SELECT f.* FROM public.platform_admin_feedback_v1 f`,
		`SELECT s.* FROM public.platform_admin_survey_eligible_v1 s`,
		`SELECT public.platform_admin_reveal_contact(gen_random_uuid(), gen_random_uuid(), 'email')`,
	} {
		if _, err := repo.read.Exec(ctx, sql); err == nil {
			t.Fatalf("reader ran: %s", sql)
		}
	}

	// The masked forms the reader does get match the Go masks, and the hash matches an exact email.
	var maskedEmail, maskedPhone *string
	var hasEmail, hasPhone bool
	if err := repo.read.QueryRow(ctx, `SELECT email_masked, phone_masked, has_email, has_phone FROM public.platform_admin_customers_v1 WHERE user_id=$1`, user).Scan(&maskedEmail, &maskedPhone, &hasEmail, &hasPhone); err != nil {
		t.Fatal(err)
	}
	wantEmail, wantPhone := maskedContacts(&email, &phone)
	if maskedEmail == nil || *maskedEmail != *wantEmail || maskedPhone == nil || *maskedPhone != *wantPhone || !hasEmail || !hasPhone {
		t.Fatalf("masked forms differ: %v %v", maskedEmail, maskedPhone)
	}
	// Finding a customer by part of the address works, in any case, without the address being readable.
	for part, want := range map[string]bool{"isolation." + user[:8]: true, "ISOLATION": true, "mail.test": true, "example-mail": true, "ab": false, "": false, "nobody-here": false} {
		var hit bool
		if err := repo.read.QueryRow(ctx, `SELECT public.platform_admin_email_contains($1::uuid, $2)`, user, part).Scan(&hit); err != nil || hit != want {
			t.Fatalf("email part %q: got %v want %v (%v)", part, hit, want, err)
		}
	}
	// The same through the directory query the admin screen runs (name or part of the email).
	var listed int
	if err := repo.read.QueryRow(ctx, `SELECT count(*) FROM public.platform_admin_customers_v1 c WHERE c.user_id=$1 AND (public.platform_admin_email_contains(c.user_id, nullif(split_part($2, E'', 2), '')))`, user, "%x%example-mail").Scan(&listed); err != nil || listed != 1 {
		t.Fatalf("directory email-part search: %d %v", listed, err)
	}

	// Mask parity with Go on awkward inputs.
	var nullsStayNull bool
	if err := repo.read.QueryRow(ctx, `SELECT public.platform_admin_mask_email(NULL) IS NULL AND public.platform_admin_mask_phone(NULL) IS NULL`).Scan(&nullsStayNull); err != nil || !nullsStayNull {
		t.Fatalf("a missing contact must stay NULL, not '***': %v", err)
	}
	for _, raw := range []string{"", "  ", "a@b", "ab@cd", "a@b.c", "x@y.", "@a.b", "abc@", "plain", "me@sub.example.co.uk", "é@ü.example", " pad@mail.test ", "a@@b.cc", "\talice@example.com\t", " a@b.cc　", " x@y.zz\n"} {
		var got *string
		if err := repo.read.QueryRow(ctx, `SELECT public.platform_admin_mask_email($1)`, raw).Scan(&got); err != nil {
			t.Fatal(err)
		}
		want := maskEmail(raw)
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Fatalf("mask_email(%q): sql=%v go=%v", raw, deref(got), deref(want))
		}
	}
	for _, raw := range []string{"", "+", "+84901234567", "84901234567", "+1234567", "+12345678", "abc12345678", "+84 901 234 567", " +84901234567 ", "\t+84901234567\t", " +84901234567 "} {
		var got *string
		if err := repo.read.QueryRow(ctx, `SELECT public.platform_admin_mask_phone($1)`, raw).Scan(&got); err != nil {
			t.Fatal(err)
		}
		want := maskPhone(raw)
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Fatalf("mask_phone(%q): sql=%v go=%v", raw, deref(got), deref(want))
		}
	}

	// Without evidence the audit login gets nothing; with fresh evidence for the exact tuple it gets the value.
	disclosure := uuid.NewString()
	if _, _, err := repo.CustomerContact(ctx, disclosure, user, "email"); err == nil {
		t.Fatal("reveal without authorized evidence succeeded")
	}
	evidence := contactDisclosureAudit{RequestID: disclosure, Subject: uuid.NewString(), SessionJTI: uuid.NewString(), CustomerID: user, Field: "email", Purpose: "customer_support", Outcome: "authorized"}
	if err := repo.AuditContactDisclosure(ctx, evidence); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.CustomerContact(ctx, disclosure, user, "phone"); err == nil {
		t.Fatal("evidence for email revealed the phone")
	}
	if _, _, err := repo.CustomerContact(ctx, disclosure, uuid.NewString(), "email"); err == nil {
		t.Fatal("evidence for another customer revealed a value")
	}
	value, ok, err := repo.CustomerContact(ctx, disclosure, user, "email")
	if err != nil || !ok || value != email {
		t.Fatalf("reveal with evidence: %q %v %v", value, ok, err)
	}
	// Evidence dated in the future is refused (the audit login can choose recorded_at).
	future := uuid.NewString()
	if _, err := admin.Exec(ctx, `INSERT INTO public.platform_admin_contact_disclosure_audit
(disclosure_id,operator_subject_id,session_jti,customer_id,contact_field,purpose,outcome,recorded_at)
VALUES ($1,$2,$3,$4,'email','customer_support','authorized',now()+interval '1 hour')`, future, uuid.NewString(), uuid.NewString(), user); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.CustomerContact(ctx, future, user, "email"); err == nil {
		t.Fatal("future-dated evidence revealed a value")
	}
	// No other role holds EXECUTE on the reveal function.
	var holders []string
	if err := admin.QueryRow(ctx, `SELECT coalesce(array_agg(DISTINCT r.rolname ORDER BY r.rolname), '{}')
FROM pg_proc p CROSS JOIN LATERAL aclexplode(p.proacl) acl JOIN pg_roles r ON r.oid=acl.grantee
WHERE p.oid='public.platform_admin_reveal_contact(uuid,uuid,text)'::regprocedure`).Scan(&holders); err != nil || len(holders) != 2 {
		t.Fatalf("reveal function ACL holders: %v (%v)", holders, err)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
