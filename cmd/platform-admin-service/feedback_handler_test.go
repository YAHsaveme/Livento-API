package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func i64(v int64) *int64 { return &v }

type feedbackRouteRepo struct {
	stubRepository
	summary FeedbackSummaryResult
	page    FeedbackPageResult
	queries []feedbackQuery
}

func (r *feedbackRouteRepo) recordFeedbackRead(ctx context.Context, q feedbackQuery) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	r.queries = append(r.queries, q)
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 5*time.Second || len(r.audits) == 0 || r.audits[len(r.audits)-1].Outcome != "allowed" {
		return context.DeadlineExceeded
	}
	return r.errorRead
}
func (r *feedbackRouteRepo) AdminFeedbackSummary(ctx context.Context, q feedbackQuery) (FeedbackSummaryResult, error) {
	err := r.recordFeedbackRead(ctx, q)
	return r.summary, err
}
func (r *feedbackRouteRepo) AdminFeedbackList(ctx context.Context, q feedbackQuery) (FeedbackPageResult, error) {
	err := r.recordFeedbackRead(ctx, q)
	return r.page, err
}

func TestFeedbackStatusQuery(t *testing.T) {
	now := time.Now()
	for _, raw := range []string{"new", "reviewed", "closed", "resolved", "", "NEW"} {
		q, err := parseFeedbackListQuery(url.Values{"status": {raw}}, now)
		switch raw {
		case "new", "reviewed", "closed":
			if err != nil || q.Status != raw {
				t.Fatalf("status %q: %+v, %v", raw, q, err)
			}
		default:
			if err == nil {
				t.Fatalf("accepted invalid status %q", raw)
			}
		}
	}
}

func TestFeedbackQueryValidation(t *testing.T) {
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	from := now.Add(-31 * 24 * time.Hour).Format(time.RFC3339)
	to := now.Format(time.RFC3339)
	for _, bucket := range []string{"day", "week", "month", "year"} {
		q, err := parseFeedbackSummaryQuery(url.Values{"from": {from}, "to": {to}, "bucket": {bucket}}, now)
		if err != nil || q.Bucket != bucket {
			t.Fatalf("valid summary bucket %s rejected: %+v %v", bucket, q, err)
		}
	}
	for _, values := range []url.Values{
		{"bucket": {"quarter"}}, {"rating": {"1"}}, {"bucket": {"day", "week"}},
		{"from": {now.Add(-367 * 24 * time.Hour).Format(time.RFC3339)}, "to": {to}},
	} {
		if _, err := parseFeedbackSummaryQuery(values, now); err == nil {
			t.Fatalf("invalid summary query accepted: %v", values)
		}
	}
	q, err := parseFeedbackListQuery(url.Values{"from": {from}, "to": {to}, "category": {"product"}, "rating": {"1"}, "follow_up": {"true"}, "limit": {"100"}, "offset": {"10000"}}, now)
	if err != nil || q.Category != "product" || q.Rating == nil || *q.Rating != 1 || q.FollowUp == nil || !*q.FollowUp || q.Limit != 100 || q.Offset != 10000 {
		t.Fatalf("valid list query rejected: %+v %v", q, err)
	}
	for _, values := range []url.Values{
		{"category": {"viewer"}}, {"rating": {"0"}}, {"rating": {"6"}}, {"follow_up": {"yes"}},
		{"limit": {"0"}}, {"limit": {"101"}}, {"offset": {"10001"}}, {"bucket": {"day"}}, {"source": {"studio"}},
	} {
		if _, err := parseFeedbackListQuery(values, now); err == nil {
			t.Fatalf("invalid list query accepted: %v", values)
		}
	}
}

func feedbackRequest(t *testing.T, h http.Handler, c adminConfig, method, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestFeedbackRoutesAreReadOnlyAuditedAndPlainJSON(t *testing.T) {
	c := testConfig()
	now := time.Now().UTC().Truncate(time.Microsecond)
	repo := &feedbackRouteRepo{
		summary: FeedbackSummaryResult{Availability: "available", Window: window{now.Add(-24 * time.Hour), now}, Bucket: "day", Submissions: i64(1), UniqueCustomers: i64(1), FollowUpAllowed: i64(1), NewUnresolved: i64(1), RatingDistribution: []FeedbackRatingCount{}, CategoryDistribution: []FeedbackCount{}, SourceDistribution: []FeedbackCount{}, Trend: []FeedbackTrendBucket{}},
		page:    FeedbackPageResult{Availability: "available", Items: []FeedbackItem{{ID: "10000000-0000-4000-8000-000000000001", Message: "<script>alert(1)</script>", Category: "product", Source: "studio"}}, Total: i64(1), Limit: 25, Offset: 0},
	}
	h := newHandler(c, repo, func() time.Time { return now })
	token := adminToken(t, c)
	from, to := now.Add(-24*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339)

	summary := feedbackRequest(t, h, c, http.MethodGet, adminPrefix+"feedback/summary?from="+url.QueryEscape(from)+"&to="+url.QueryEscape(to)+"&bucket=day", token)
	if summary.Code != http.StatusOK {
		t.Fatalf("summary status=%d body=%s", summary.Code, summary.Body.String())
	}
	list := feedbackRequest(t, h, c, http.MethodGet, adminPrefix+"feedback?from="+url.QueryEscape(from)+"&to="+url.QueryEscape(to)+"&category=product&rating=1&follow_up=true", token)
	if list.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", list.Code, list.Body.String())
	}
	var page FeedbackPageResult
	if err := json.Unmarshal(list.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Message != "<script>alert(1)</script>" {
		t.Fatalf("customer-authored text changed or missing: %+v", page.Items)
	}
	if strings.Contains(list.Body.String(), "<script>") {
		t.Fatal("JSON response must HTML-escape script delimiters")
	}
	if got := len(repo.queries); got != 2 {
		t.Fatalf("reads=%d want=2", got)
	}
	before := len(repo.queries)
	post := feedbackRequest(t, h, c, http.MethodPost, adminPrefix+"feedback", token)
	if post.Code != http.StatusNotFound || len(repo.queries) != before {
		t.Fatalf("admin write route must stay absent: status=%d reads=%d", post.Code, len(repo.queries))
	}
	merchant := feedbackRequest(t, h, c, http.MethodGet, adminPrefix+"feedback", merchantToken(t, c, "owner"))
	if merchant.Code != http.StatusForbidden || len(repo.queries) != before {
		t.Fatalf("merchant token reached feedback read: status=%d reads=%d", merchant.Code, len(repo.queries))
	}
}

func TestFeedbackAvailabilityDistinguishesUnknownFromMeasuredZero(t *testing.T) {
	c := testConfig()
	now := time.Now().UTC().Truncate(time.Microsecond)
	token := adminToken(t, c)
	path := adminPrefix + "feedback/summary?from=" + url.QueryEscape(now.Add(-24*time.Hour).Format(time.RFC3339)) + "&to=" + url.QueryEscape(now.Format(time.RFC3339)) + "&bucket=day"

	unknownRepo := &feedbackRouteRepo{summary: FeedbackSummaryResult{Availability: "unknown", Reason: "feedback_producer_unavailable", Window: window{now.Add(-24 * time.Hour), now}, Bucket: "day"}}
	unknown := feedbackRequest(t, newHandler(c, unknownRepo, func() time.Time { return now }), c, http.MethodGet, path, token)
	if unknown.Code != http.StatusOK || !strings.Contains(unknown.Body.String(), `"submissions":null`) {
		t.Fatalf("unknown producer fabricated a count: %d %s", unknown.Code, unknown.Body.String())
	}

	zero := int64(0)
	zeroRepo := &feedbackRouteRepo{summary: FeedbackSummaryResult{Availability: "available", Window: window{now.Add(-24 * time.Hour), now}, Bucket: "day", Submissions: &zero, UniqueCustomers: &zero, FollowUpAllowed: &zero, NewUnresolved: &zero, RatingDistribution: []FeedbackRatingCount{}, CategoryDistribution: []FeedbackCount{}, SourceDistribution: []FeedbackCount{}, Trend: []FeedbackTrendBucket{}}}
	measured := feedbackRequest(t, newHandler(c, zeroRepo, func() time.Time { return now }), c, http.MethodGet, path, token)
	if measured.Code != http.StatusOK || !strings.Contains(measured.Body.String(), `"submissions":0`) {
		t.Fatalf("measured zero lost: %d %s", measured.Code, measured.Body.String())
	}
}
