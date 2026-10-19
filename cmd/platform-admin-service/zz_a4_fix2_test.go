package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestA4RouteFiltersBeforeAudit(t *testing.T) {
	c := testConfig()
	token := adminToken(t, c)
	for route, filters := range map[string][]string{
		"revenue":        {"search=private%40invalid.test", "search=+", "state=active", "state=inactive", "search=x&plan=known"},
		"audit-security": {"search=private%40invalid.test", "state=active", "plan=private-plan", "plan=+", "search=x&state=active&plan=p"},
	} {
		for _, filters := range filters {
			t.Run(route+"/"+filters, func(t *testing.T) {
				s := &stubRepository{}
				w := request(newHandler(c, s, time.Now), "GET", adminPrefix+route+"?"+filters, token)
				if w.Code != 400 || !strings.Contains(w.Body.String(), `"code":"PLATFORM_ADMIN_INVALID_QUERY"`) || w.Header().Get("Cache-Control") != "no-store" || s.reads != 0 || len(s.audits) != 1 || s.audits[0].Route != route || s.audits[0].Outcome != "invalid_request" || s.audits[0].Query != nil {
					t.Fatalf("unsupported filters must fail before allowed audit/read: status=%d body=%s reads=%d audits=%+v", w.Code, w.Body.String(), s.reads, s.audits)
				}
			})
		}
	}
}

func TestA4MicrosecondWindows(t *testing.T) {
	c := testConfig()
	token := adminToken(t, c)
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for _, route := range []string{"dashboard", "overview"} {
		t.Run(route+"/collapsed", func(t *testing.T) {
			values := url.Values{"from": {base.Add(time.Nanosecond).Format(time.RFC3339Nano)}, "to": {base.Add(500 * time.Nanosecond).Format(time.RFC3339Nano)}}
			s := &stubRepository{}
			w := request(newHandler(c, s, time.Now), "GET", adminPrefix+route+"?"+values.Encode(), token)
			if w.Code != 400 || !strings.Contains(w.Body.String(), `"code":"PLATFORM_ADMIN_INVALID_QUERY"`) || s.reads != 0 || len(s.audits) != 1 || s.audits[0].Outcome != "invalid_request" || s.audits[0].Query != nil {
				t.Fatalf("collapsed window must fail before scoped audit/read: %d %s reads=%d audits=%+v", w.Code, w.Body.String(), s.reads, s.audits)
			}
		})
		t.Run(route+"/normalized_before_bounds", func(t *testing.T) {
			days := 31
			if route == "overview" {
				days = 366
			}
			from := base.Add(-time.Duration(days) * 24 * time.Hour)
			values := url.Values{"from": {from.Add(time.Nanosecond).In(time.FixedZone("browser", 7*3600)).Format(time.RFC3339Nano)}, "to": {base.Add(999 * time.Nanosecond).Format(time.RFC3339Nano)}}
			s := &stubRepository{}
			w := request(newHandler(c, s, time.Now), "GET", adminPrefix+route+"?"+values.Encode(), token)
			if w.Code != 200 || s.reads != 1 || len(s.audits) != 1 || s.audits[0].Query == nil {
				t.Fatalf("microsecond-normalized max window: %d %s audits=%+v", w.Code, w.Body.String(), s.audits)
			}
			q := s.audits[0].Query
			if q.From != from || q.To != base || q.From.Location() != time.UTC || q.To.Location() != time.UTC {
				t.Fatalf("scope must be UTC microseconds: %+v", q)
			}
		})
	}
	// Omitted timestamps also use database precision.
	now := base.Add(123456789 * time.Nanosecond)
	q, err := parseQuery(url.Values{}, now)
	bq, berr := parseBusinessQuery(url.Values{}, now)
	if err != nil || berr != nil || q.To != now.Truncate(time.Microsecond) || bq.To != q.To || bq.From != q.From {
		t.Fatalf("default precision: dashboard=%+v business=%+v errors=%v/%v", q, bq, err, berr)
	}
}

func TestGatewayPlatformAdminQuerySafeAccessLogs(t *testing.T) {
	locationRE := regexp.MustCompile(`(?s)location\s+\^~\s+/api/v1/platform-admin/\s*\{([^{}]*)\}`)
	formatRE := regexp.MustCompile(`(?s)log_format\s+platform_admin_safe\s+escape=json\s+(.*?);`)
	variableRE := regexp.MustCompile(`\$[a-zA-Z_][a-zA-Z0-9_]*`)
	allowed := map[string]bool{"$time_iso8601": true, "$request_method": true, "$platform_admin_route": true, "$status": true, "$body_bytes_sent": true, "$request_time": true, "$upstream_response_time": true, "$request_id": true}
	for _, path := range []string{"deployments/nginx/nginx.conf", "deployments/free-preview/gateway.conf"} {
		t.Run(path, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(path)))
			if err != nil {
				t.Fatal(err)
			}
			// Comments cannot satisfy the contract.
			text := regexp.MustCompile(`(?m)#.*$`).ReplaceAllString(string(data), "")
			locations := locationRE.FindAllStringSubmatch(text, -1)
			if len(locations) != 1 {
				t.Fatalf("expected exactly one admin location, got %d", len(locations))
			}
			logs := regexp.MustCompile(`access_log\s+([^;]+);`).FindAllStringSubmatch(locations[0][1], -1)
			if len(logs) != 1 || len(strings.Fields(logs[0][1])) != 2 || strings.Fields(logs[0][1])[1] != "platform_admin_safe" || strings.Fields(logs[0][1])[0] == "off" {
				t.Errorf("admin location must override inherited access logs with safe format: %s", locations[0][1])
			}
			formats := formatRE.FindAllStringSubmatch(text, -1)
			if len(formats) != 1 {
				t.Fatalf("expected dedicated query-safe JSON format, got %d", len(formats))
			}
			seen := map[string]bool{}
			for _, v := range variableRE.FindAllString(formats[0][1], -1) {
				if !allowed[v] {
					t.Errorf("unsafe/unreviewed variable in admin access log: %s", v)
				}
				seen[v] = true
			}
			for _, required := range []string{"$request_method", "$platform_admin_route", "$status", "$request_id", "$request_time"} {
				if !seen[required] {
					t.Errorf("missing operational log field %s", required)
				}
			}
		})
	}
}

// Observe the real repository's ordering without replacing its query semantics.
type a4RevenueObservedRepository struct {
	repository
	audits []auditRecord
	reads  int
}

func (s *a4RevenueObservedRepository) Audit(ctx context.Context, a auditRecord) error {
	s.audits = append(s.audits, a)
	return s.repository.Audit(ctx, a)
}

func (s *a4RevenueObservedRepository) AdminRevenue(ctx context.Context, q businessQuery) (AdminRevenueResult, error) {
	s.reads++
	if len(s.audits) != 1 || s.audits[0].Outcome != "allowed" {
		return AdminRevenueResult{}, errors.New("missing pre-read allowed audit")
	}
	return s.repository.AdminRevenue(ctx, q)
}

func TestA4PostgresUnknownRevenuePlan(t *testing.T) {
	repo, admin := testPGRepo(t)
	c := testConfig()
	now := time.Now().UTC().Truncate(time.Microsecond)
	values := url.Values{"from": {now.Add(-24 * time.Hour).Format(time.RFC3339Nano)}, "to": {now.Format(time.RFC3339Nano)}, "plan": {"unknown_" + uuid.NewString()}}
	s := &a4RevenueObservedRepository{repository: repo}
	// The observer wraps only the read/audit surface; the durable session check
	// still runs against the real PostgreSQL session table.
	w := request(newHandler(c, s, func() time.Time { return now }, withSessions(repo)), "GET", adminPrefix+"revenue?"+values.Encode(), adminToken(t, c))
	if w.Code != 200 || s.reads != 1 || len(s.audits) != 1 || s.audits[0].Outcome != "allowed" || s.audits[0].Query == nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unknown plan must be measured empty after normal audit: status=%d body=%s reads=%d audits=%+v", w.Code, w.Body.String(), s.reads, s.audits)
	}
	var out AdminRevenueResult
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Transactions != 0 || out.PaidCount != 0 || out.Pending != 0 || out.Failed != 0 || out.Cancelled != 0 || out.Expired != 0 || out.PaidRevenue.Availability != "available" || out.PaidRevenue.Value == nil || *out.PaidRevenue.Value != 0 || out.AOV.Availability != "unknown" || out.AOV.Value != nil || out.AOV.Reason != "no_valid_paid_order_denominator" || out.Series == nil || len(out.Series) != 0 || out.ByPlan == nil || len(out.ByPlan) != 0 || out.ByMerchant == nil || len(out.ByMerchant) != 0 {
		t.Fatalf("truthful measured empty result: %+v", out)
	}
	var count int
	if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM public.platform_admin_audit WHERE subject_id=$1 AND route='revenue' AND outcome='allowed' AND window_from=$2 AND window_to=$3`, operatorSubject, now.Add(-24*time.Hour), now).Scan(&count); err != nil || count != 1 {
		t.Fatalf("one durable allowed scope required: count=%d err=%v", count, err)
	}
}

func TestA4PostgresRejectedQueries(t *testing.T) {
	repo, admin := testPGRepo(t)
	now := time.Now().UTC().Truncate(time.Second)
	collapsed := url.Values{"from": {now.Add(-time.Hour + time.Nanosecond).Format(time.RFC3339Nano)}, "to": {now.Add(-time.Hour + 500*time.Nanosecond).Format(time.RFC3339Nano)}}.Encode()
	for _, tc := range []struct{ route, raw string }{
		{"revenue", "search=private%40invalid.test"}, {"revenue", "state=active"},
		{"audit-security", "search=private%40invalid.test"}, {"audit-security", "state=active"}, {"audit-security", "plan=private-plan"},
		{"dashboard", collapsed}, {"overview", collapsed},
	} {
		t.Run(tc.route+"/"+tc.raw, func(t *testing.T) {
			c := testConfig()
			subject := uuid.NewString()
			c.Subjects = map[string]bool{subject: true}
			token := subjectToken(t, c, subject)
			var err error
			// A nil read pool makes any attempted repository read fail this test;
			// the auditor still writes through the real restricted runtime pool.
			auditOnly := &pgRepository{audit: repo.audit}
			w := request(newHandler(c, auditOnly, func() time.Time { return now }), "GET", adminPrefix+tc.route+"?"+tc.raw, token)
			if w.Code != 400 || !strings.Contains(w.Body.String(), `"code":"PLATFORM_ADMIN_INVALID_QUERY"`) || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("real rejected request: %d %s", w.Code, w.Body.String())
			}
			var total, invalid int
			err = admin.QueryRow(context.Background(), `SELECT count(*),count(*) FILTER(WHERE route=$2 AND outcome='invalid_request' AND window_from IS NULL AND window_to IS NULL AND page_limit IS NULL AND page_offset IS NULL) FROM public.platform_admin_audit WHERE subject_id=$1`, subject, tc.route).Scan(&total, &invalid)
			if err != nil || total != 1 || invalid != 1 {
				t.Fatalf("exactly one unscoped invalid_request audit: total=%d invalid=%d err=%v", total, invalid, err)
			}
		})
	}
}
