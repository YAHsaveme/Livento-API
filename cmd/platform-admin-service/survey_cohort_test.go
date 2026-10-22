package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func surveyEmail(v string) *string { return &v }

type surveyRouteRepo struct {
	stubRepository
	page    SurveyContactPage
	queries []surveyQuery
}

func (s *surveyRouteRepo) AdminSurveyCandidates(ctx context.Context, q surveyQuery) (SurveyContactPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	s.queries = append(s.queries, q)
	if len(s.audits) == 0 || s.audits[len(s.audits)-1].Outcome != "allowed" {
		return SurveyContactPage{}, errors.New("read happened before audit")
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
		return SurveyContactPage{}, errors.New("missing bounded context")
	}
	return s.page, s.errorRead
}

type surveyAnalyticsStub struct {
	ids      []string
	activity AnalyticsUserActivityReport
	err      error
}

func (a *surveyAnalyticsStub) Surface(context.Context, string, time.Time, time.Time, string) (AnalyticsSurfaceReport, error) {
	return AnalyticsSurfaceReport{}, a.err
}
func (a *surveyAnalyticsStub) Realtime(context.Context) (AnalyticsRealtimeReport, error) {
	return AnalyticsRealtimeReport{}, a.err
}
func (a *surveyAnalyticsStub) Geography(context.Context, time.Time, time.Time, string) (AnalyticsGeographyReport, error) {
	return AnalyticsGeographyReport{}, a.err
}
func (a *surveyAnalyticsStub) DataQuality(context.Context, time.Time, time.Time, string) (AnalyticsDataQualityReport, error) {
	return AnalyticsDataQualityReport{}, a.err
}
func (a *surveyAnalyticsStub) UserActivity(_ context.Context, ids []string, _, _ time.Time) (AnalyticsUserActivityReport, error) {
	a.ids = append([]string(nil), ids...)
	return a.activity, a.err
}

func TestSurveyQueryBoundsAndAllowlist(t *testing.T) {
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	valid := url.Values{
		"channel": {"email"}, "cohort": {"feedback_followup"},
		"from": {now.Add(-31 * 24 * time.Hour).Format(time.RFC3339)},
		"to":   {now.Format(time.RFC3339)}, "limit": {"100"}, "offset": {"10000"},
	}
	q, err := parseSurveyQuery(valid, now)
	if err != nil || q.Channel != "email" || q.Cohort != "feedback_followup" || q.Limit != 100 || q.Offset != 10000 {
		t.Fatalf("valid survey query rejected: %+v %v", q, err)
	}
	for _, values := range []url.Values{
		{"channel": {""}, "cohort": {"new_customer"}},
		{"channel": {"sms"}, "cohort": {"new_customer"}},
		{"channel": {"email"}, "cohort": {"sentiment"}},
		{"channel": {"email"}, "cohort": {"new_customer"}, "limit": {"101"}},
		{"channel": {"email"}, "cohort": {"new_customer"}, "offset": {"10001"}},
		{"channel": {"email"}, "cohort": {"new_customer"}, "from": {now.Add(-367 * 24 * time.Hour).Format(time.RFC3339)}},
		{"channel": {"email"}, "cohort": {"new_customer"}, "export": {"csv"}},
	} {
		if _, err := parseSurveyQuery(values, now); err == nil {
			t.Fatalf("accepted invalid survey query: %v", values)
		}
	}
}

func TestSurveyRouteIsReadOnlyAdminAndAuditedBeforeRead(t *testing.T) {
	c := testConfig()
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	query := "?channel=email&cohort=new_customer&from=2026-10-01T00:00:00Z&to=2026-10-09T00:00:00Z&limit=25&offset=0"
	for _, tc := range []struct {
		name, method, token string
		want                int
	}{
		{"admin", http.MethodGet, adminToken(t, c), http.StatusOK},
		{"merchant", http.MethodGet, merchantToken(t, c, "owner"), http.StatusForbidden},
		{"post", http.MethodPost, adminToken(t, c), http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &surveyRouteRepo{page: SurveyContactPage{Availability: "available", Channel: "email", Cohort: "new_customer", Items: []SurveyContact{}, Limit: 25}}
			h := newHandler(c, repo, func() time.Time { return now })
			w := request(h, tc.method, adminPrefix+"survey-contacts"+query, tc.token)
			if w.Code != tc.want {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if tc.want == http.StatusOK {
				if repo.reads != 1 || len(repo.audits) != 1 || repo.audits[0].Route != "survey-contacts" || repo.audits[0].Outcome != "allowed" {
					t.Fatalf("read/audit=%d %+v", repo.reads, repo.audits)
				}
			} else if repo.reads != 0 {
				t.Fatalf("denied request reached repository")
			}
		})
	}
}

func TestActiveStudioSurveyFiltersOnlyEvaluatedCandidatePage(t *testing.T) {
	c := testConfig()
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	id1 := "11111111-1111-4111-8111-111111111111"
	id2 := "22222222-2222-4222-8222-222222222222"
	active, inactive := true, false
	repo := &surveyRouteRepo{page: SurveyContactPage{
		Availability: "available", Channel: "email", Cohort: "active_studio", Limit: 2,
		Items:             []SurveyContact{{UserID: id1, EmailMasked: maskEmail("one@invalid.test")}, {UserID: id2, EmailMasked: maskEmail("two@invalid.test")}},
		HasMoreCandidates: true,
	}}
	analytics := &surveyAnalyticsStub{activity: AnalyticsUserActivityReport{
		Availability: "available", From: now.Add(-24 * time.Hour), To: now,
		Items: []AnalyticsUserActivity{{UserID: id1, ActiveInWindow: &active}, {UserID: id2, ActiveInWindow: &inactive}},
	}}
	h := newHandler(c, repo, func() time.Time { return now }, withAnalytics(analytics))
	w := request(h, http.MethodGet, adminPrefix+"survey-contacts?channel=email&cohort=active_studio&limit=2", adminToken(t, c))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out SurveyContactPage
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(analytics.ids) != 2 || analytics.ids[0] != id1 || analytics.ids[1] != id2 {
		t.Fatalf("analytics received wrong candidate IDs: %v", analytics.ids)
	}
	if out.Availability != "available" || len(out.Items) != 1 || out.Items[0].UserID != id1 || out.EvaluatedCandidates != 2 || !out.HasMoreCandidates {
		t.Fatalf("sparse active Studio page misrepresented: %+v", out)
	}
}

func TestActiveStudioSurveyUnavailableAndIncompleteStayUnknown(t *testing.T) {
	c := testConfig()
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	id := "11111111-1111-4111-8111-111111111111"
	for _, tc := range []struct {
		name      string
		analytics analyticsReader
	}{
		{"missing-client", nil},
		{"unavailable", &surveyAnalyticsStub{activity: AnalyticsUserActivityReport{Availability: "unknown", Reason: "coverage_missing"}}},
		{"incomplete", &surveyAnalyticsStub{activity: AnalyticsUserActivityReport{Availability: "available", Items: []AnalyticsUserActivity{{UserID: id}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &surveyRouteRepo{page: SurveyContactPage{Availability: "available", Channel: "email", Cohort: "active_studio", Items: []SurveyContact{{UserID: id, EmailMasked: maskEmail("one@invalid.test")}}, Limit: 25}}
			h := newHandler(c, repo, func() time.Time { return now }, withAnalytics(tc.analytics))
			w := request(h, http.MethodGet, adminPrefix+"survey-contacts?channel=email&cohort=active_studio", adminToken(t, c))
			if w.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			var out SurveyContactPage
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Availability != "unknown" || len(out.Items) != 0 || out.EvaluatedCandidates != 0 {
				t.Fatalf("unavailable activity became a measured cohort: %+v", out)
			}
		})
	}
}

func TestSurveyAuditMigrationContract(t *testing.T) {
	for _, suffix := range []string{"up", "down"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", "000068_platform_admin_survey_route_audit."+suffix+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		sql := string(raw)
		if strings.Contains(sql, "GRANT") || strings.Contains(sql, "CREATE ROLE") || strings.Contains(sql, "DROP TABLE") {
			t.Fatalf("audit route migration changes privileges/schema ownership: %s", suffix)
		}
		if suffix == "up" && !strings.Contains(sql, "'survey-contacts'") {
			t.Fatal("survey route missing from audit allowlist")
		}
		if suffix == "down" && strings.Contains(sql, "'survey-contacts'") {
			t.Fatal("rollback must restore the pre-C6 route allowlist")
		}
	}
}

func TestSurveyCohortPostgresSemantics(t *testing.T) {
	repo, admin := testPGRepo(t)
	ctx := context.Background()
	to := time.Now().UTC().Truncate(time.Second)
	from := to.Add(-7 * 24 * time.Hour)
	tenant := "70000000-0000-4000-8000-000000000001"
	users := map[string]string{
		"low":       "71000000-0000-4000-8000-000000000001",
		"high":      "71000000-0000-4000-8000-000000000002",
		"no_follow": "71000000-0000-4000-8000-000000000003",
		"unknown":   "71000000-0000-4000-8000-000000000004",
		"opted_out": "71000000-0000-4000-8000-000000000005",
		"no_phone":  "71000000-0000-4000-8000-000000000006",
		"paying":    "71000000-0000-4000-8000-000000000007",
	}
	for name, id := range users {
		execSQL(t, admin, `INSERT INTO users(id,email,password_hash,created_at) VALUES ($1,$2,'test',$3)`, id, "survey-"+name+"@invalid.test", to.Add(-2*time.Hour))
	}
	execSQL(t, admin, `INSERT INTO tenants(id,name,slug,created_by) VALUES ($1,'Survey Workspace','survey-c6',$2)`, tenant, users["low"])
	for _, id := range users {
		execSQL(t, admin, `INSERT INTO tenant_members(tenant_id,user_id,role) VALUES ($1,$2,'member')`, tenant, id)
	}
	for i, key := range []string{"low", "high", "no_follow", "paying"} {
		execSQL(t, admin, `INSERT INTO customer_contact_profiles(user_id,phone_e164,phone_verified_at,survey_email_consent,survey_phone_consent) VALUES ($1,$2,CURRENT_TIMESTAMP,'opted_in','opted_in')`, users[key], "+8491000000"+strconv.Itoa(i))
	}
	execSQL(t, admin, `INSERT INTO customer_contact_profiles(user_id,phone_e164,phone_verified_at,survey_email_consent,survey_phone_consent) VALUES ($1,'+84919999991',CURRENT_TIMESTAMP,'unknown','unknown')`, users["unknown"])
	execSQL(t, admin, `INSERT INTO customer_contact_profiles(user_id,phone_e164,phone_verified_at,survey_email_consent,survey_phone_consent) VALUES ($1,'+84919999992',CURRENT_TIMESTAMP,'opted_out','opted_out')`, users["opted_out"])
	execSQL(t, admin, `INSERT INTO customer_contact_profiles(user_id,phone_e164,survey_email_consent,survey_phone_consent) VALUES ($1,NULL,'opted_in','opted_in')`, users["no_phone"])

	for _, row := range []struct {
		key    string
		rating int
		follow bool
	}{{"low", 1, true}, {"high", 4, true}, {"no_follow", 1, false}, {"unknown", 1, true}, {"opted_out", 1, true}} {
		execSQL(t, admin, `INSERT INTO customer_feedback(user_id,tenant_id,category,rating,message,allow_follow_up,created_at) VALUES ($1,$2,'product',$3,'survey fixture',$4,$5)`, users[row.key], tenant, row.rating, row.follow, to.Add(-time.Hour))
	}
	plan := "72000000-0000-4000-8000-000000000001"
	execSQL(t, admin, `INSERT INTO service_plans(id,code,name,amount_vnd,original_amount_vnd,billing_period_months) VALUES ($1,'survey_paid','Survey Paid',99000,99000,1)`, plan)
	execSQL(t, admin, `INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at) VALUES ($1,$2,$3,'momo',$4,$4,99000,'paid',$5,$7,$6)`, tenant, users["paying"], plan, "survey-paid-order", to.Add(time.Hour), to.Add(-30*time.Minute), from)
	execSQL(t, admin, `INSERT INTO payment_orders(tenant_id,user_id,plan_id,provider,provider_order_id,idempotency_key,amount_vnd,status,expires_at,created_at,paid_at) VALUES ($1,$2,$3,'momo',$4,$4,99000,'paid',$5,$7,$6)`, tenant, users["paying"], plan, "survey-paid-later", to.Add(3*time.Hour), to.Add(2*time.Hour), from)

	readIDs := func(channel, cohort string) []string {
		t.Helper()
		page, err := repo.AdminSurveyCandidates(ctx, surveyQuery{From: from, To: to, Channel: channel, Cohort: cohort, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.UserID)
		}
		return ids
	}
	contains := func(ids []string, id string) bool {
		for _, got := range ids {
			if got == id {
				return true
			}
		}
		return false
	}
	follow := readIDs("email", "feedback_followup")
	if !contains(follow, users["low"]) || !contains(follow, users["high"]) || contains(follow, users["no_follow"]) || contains(follow, users["unknown"]) || contains(follow, users["opted_out"]) {
		t.Fatalf("feedback-followup eligibility wrong: %v", follow)
	}
	low := readIDs("email", "low_rating")
	if len(low) != 1 || low[0] != users["low"] {
		t.Fatalf("low-rating cohort must be rating 1-2 plus follow-up: %v", low)
	}
	phoneNew := readIDs("phone", "new_customer")
	if contains(phoneNew, users["no_phone"]) || contains(phoneNew, users["unknown"]) || contains(phoneNew, users["opted_out"]) || !contains(phoneNew, users["low"]) {
		t.Fatalf("phone eligibility wrong: %v", phoneNew)
	}
	emailNew := readIDs("email", "new_customer")
	if !contains(emailNew, users["no_phone"]) || contains(emailNew, users["unknown"]) || contains(emailNew, users["opted_out"]) {
		t.Fatalf("email eligibility wrong: %v", emailNew)
	}
	activeCandidates := readIDs("email", "active_studio")
	if !contains(activeCandidates, users["low"]) || !contains(activeCandidates, users["paying"]) || contains(activeCandidates, users["unknown"]) || contains(activeCandidates, users["opted_out"]) {
		t.Fatalf("active Studio candidate page must be opted-in contacts only: %v", activeCandidates)
	}
	paid := readIDs("email", "paying_customer")
	if len(paid) != 1 || paid[0] != users["paying"] {
		t.Fatalf("paying cohort wrong: %v", paid)
	}
	if err := repo.Audit(ctx, auditRecord{Subject: operatorSubject, Route: "survey-contacts", Outcome: "allowed", Query: &query{From: from, To: to, Limit: 25}}); err != nil {
		t.Fatalf("migration 68 did not admit survey audit route: %v", err)
	}
}

func TestActiveStudioSurveyRequiresExactAnalyticsWindow(t *testing.T) {
	c := testConfig()
	now := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	id := "11111111-1111-4111-8111-111111111111"
	active := true
	repo := &surveyRouteRepo{page: SurveyContactPage{Availability: "available", Channel: "email", Cohort: "active_studio", Items: []SurveyContact{{UserID: id, EmailMasked: maskEmail("one@invalid.test")}}, Limit: 25}}
	analytics := &surveyAnalyticsStub{activity: AnalyticsUserActivityReport{Availability: "available", Items: []AnalyticsUserActivity{{UserID: id, ActiveInWindow: &active}}}}
	h := newHandler(c, repo, func() time.Time { return now }, withAnalytics(analytics))
	w := request(h, http.MethodGet, adminPrefix+"survey-contacts?channel=email&cohort=active_studio", adminToken(t, c))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out SurveyContactPage
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Availability != "unknown" || out.Reason != "studio_activity_window_mismatch" || len(out.Items) != 0 {
		t.Fatalf("missing analytics window was accepted: %+v", out)
	}
}
