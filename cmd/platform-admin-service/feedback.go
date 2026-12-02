package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	platformAdminFeedbackView       = "platform_admin_feedback_v1"
	platformAdminSurveyEligibleView = "platform_admin_survey_eligible_v1"
)

var feedbackCategories = map[string]bool{
	"product": true, "livestream": true, "ai_quality": true, "billing": true,
	"usability": true, "support": true, "other": true,
}

func parseFeedbackSummaryQuery(values url.Values, now time.Time) (feedbackQuery, error) {
	q := feedbackQuery{To: now.UTC(), Bucket: "day", Limit: 1}
	for key, values := range values {
		if len(values) != 1 || values[0] == "" {
			return q, errors.New("invalid feedback summary query")
		}
		switch key {
		case "from", "to", "bucket":
		default:
			return q, errors.New("invalid feedback summary query")
		}
	}
	var err error
	if raw := values.Get("to"); raw != "" {
		q.To, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, err
		}
	}
	q.From = q.To.Add(-24 * time.Hour)
	if raw := values.Get("from"); raw != "" {
		q.From, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, err
		}
	}
	if raw := values.Get("bucket"); raw != "" {
		q.Bucket = raw
	}
	q.From, q.To = q.From.UTC().Truncate(time.Microsecond), q.To.UTC().Truncate(time.Microsecond)
	if q.To.After(now.UTC().Add(time.Minute)) {
		return q, errors.New("future feedback window")
	}
	return q, validateFeedbackQuery(q, true)
}

func parseFeedbackListQuery(values url.Values, now time.Time) (feedbackQuery, error) {
	q := feedbackQuery{To: now.UTC(), Limit: 25}
	for key, values := range values {
		if len(values) != 1 || values[0] == "" {
			return q, errors.New("invalid feedback list query")
		}
		switch key {
		case "from", "to", "category", "rating", "follow_up", "status", "limit", "offset":
		default:
			return q, errors.New("invalid feedback list query")
		}
	}
	var err error
	if raw := values.Get("to"); raw != "" {
		q.To, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, err
		}
	}
	q.From = q.To.Add(-24 * time.Hour)
	if raw := values.Get("from"); raw != "" {
		q.From, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, err
		}
	}
	q.Category = values.Get("category")
	q.Status = values.Get("status")
	if raw := values.Get("rating"); raw != "" {
		value, parseErr := strconv.Atoi(raw)
		if parseErr != nil {
			return q, parseErr
		}
		q.Rating = &value
	}
	if raw := values.Get("follow_up"); raw != "" {
		value, parseErr := strconv.ParseBool(raw)
		if parseErr != nil || (raw != "true" && raw != "false") {
			return q, errors.New("invalid follow-up filter")
		}
		q.FollowUp = &value
	}
	if raw := values.Get("limit"); raw != "" {
		q.Limit, err = strconv.Atoi(raw)
		if err != nil {
			return q, err
		}
	}
	if raw := values.Get("offset"); raw != "" {
		q.Offset, err = strconv.Atoi(raw)
		if err != nil {
			return q, err
		}
	}
	q.From, q.To = q.From.UTC().Truncate(time.Microsecond), q.To.UTC().Truncate(time.Microsecond)
	if q.To.After(now.UTC().Add(time.Minute)) {
		return q, errors.New("future feedback window")
	}
	return q, validateFeedbackQuery(q, false)
}

func validateFeedbackQuery(q feedbackQuery, summary bool) error {
	if q.From.IsZero() || !q.To.After(q.From) || q.To.Sub(q.From) > 366*24*time.Hour || q.Limit < 1 || q.Limit > 100 || q.Offset < 0 || q.Offset > 10000 {
		return errors.New("feedback query exceeds bounds")
	}
	if q.Category != "" && !feedbackCategories[q.Category] {
		return errors.New("invalid feedback category")
	}
	if q.Rating != nil && (*q.Rating < 1 || *q.Rating > 5) {
		return errors.New("invalid feedback rating")
	}
	switch q.Status {
	case "", "new", "reviewed", "closed":
	default:
		return errors.New("invalid feedback status")
	}
	if summary {
		if q.Category != "" || q.Status != "" || q.Rating != nil || q.FollowUp != nil || q.Offset != 0 || q.Limit != 1 {
			return errors.New("unsupported feedback summary filter")
		}
		switch q.Bucket {
		case "day", "week", "month", "year":
		default:
			return errors.New("invalid feedback bucket")
		}
	} else if q.Bucket != "" {
		return errors.New("unsupported feedback list bucket")
	}
	return nil
}

func isFeedbackRoute(route string) bool {
	return route == "feedback-summary" || route == "feedback-list"
}

type feedbackRepository interface {
	AdminFeedbackSummary(context.Context, feedbackQuery) (FeedbackSummaryResult, error)
	AdminFeedbackList(context.Context, feedbackQuery) (FeedbackPageResult, error)
}

func (h *handler) serveFeedback(w http.ResponseWriter, r *http.Request, subject, route string, now time.Time) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		h.feedbackInvalidQuery(w, r, subject, route)
		return
	}
	var fq feedbackQuery
	if route == "feedback-summary" {
		fq, err = parseFeedbackSummaryQuery(values, now)
	} else {
		fq, err = parseFeedbackListQuery(values, now)
	}
	if err != nil {
		h.feedbackInvalidQuery(w, r, subject, route)
		return
	}
	auditQuery := &query{From: fq.From, To: fq.To, Limit: fq.Limit, Offset: fq.Offset}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "allowed", Query: auditQuery}); err != nil {
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	repo, ok := h.repo.(feedbackRepository)
	if !ok {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "unavailable", Query: auditQuery})
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var result any
	if route == "feedback-summary" {
		result, err = repo.AdminFeedbackSummary(ctx, fq)
	} else {
		result, err = repo.AdminFeedbackList(ctx, fq)
	}
	if err != nil {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "unavailable", Query: auditQuery})
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *handler) feedbackInvalidQuery(w http.ResponseWriter, r *http.Request, subject, route string) {
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "invalid_request"}); err != nil {
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	writeError(w, http.StatusBadRequest, "PLATFORM_ADMIN_INVALID_QUERY")
}

func feedbackRead[T any](ctx context.Context, p *pgRepository, q feedbackQuery, summary bool, read func(context.Context, pgx.Tx, feedbackQuery) (T, error)) (out T, err error) {
	if err = validateFeedbackQuery(q, summary); err != nil {
		return
	}
	q.From, q.To = q.From.UTC(), q.To.UTC()
	if q.To.After(time.Now().UTC().Add(time.Minute)) {
		return out, errors.New("future feedback window")
	}
	tx, err := p.read.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	out, err = read(ctx, tx, q)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func (p *pgRepository) AdminFeedbackSummary(ctx context.Context, q feedbackQuery) (FeedbackSummaryResult, error) {
	return feedbackRead(ctx, p, q, true, readFeedbackSummary)
}
func (p *pgRepository) AdminFeedbackList(ctx context.Context, q feedbackQuery) (FeedbackPageResult, error) {
	return feedbackRead(ctx, p, q, false, readFeedbackList)
}

func readFeedbackSummary(ctx context.Context, tx pgx.Tx, q feedbackQuery) (FeedbackSummaryResult, error) {
	out := FeedbackSummaryResult{
		Availability: "available", Window: window{q.From, q.To}, Bucket: q.Bucket,
		RatingDistribution: []FeedbackRatingCount{}, CategoryDistribution: []FeedbackCount{},
		SourceDistribution: []FeedbackCount{}, Trend: []FeedbackTrendBucket{},
	}
	var submissions, uniqueCustomers, followUp, unresolved int64
	var average *float64
	if err := tx.QueryRow(ctx, `SELECT count(*),count(DISTINCT user_id),avg(rating)::double precision,
		count(*) FILTER (WHERE allow_follow_up),count(*) FILTER (WHERE status='new')
		FROM public.platform_admin_feedback_v1 WHERE submitted_at >= $1 AND submitted_at < $2`, q.From, q.To).
		Scan(&submissions, &uniqueCustomers, &average, &followUp, &unresolved); err != nil {
		return out, err
	}
	if submissions == 0 {
		var history bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.platform_admin_feedback_v1 WHERE submitted_at < $1)`, q.To).Scan(&history); err != nil {
			return out, err
		}
		if !history {
			out.Availability, out.Reason = "unknown", "no_recorded_feedback_producer_evidence"
			return out, nil
		}
	}
	out.Submissions, out.UniqueCustomers, out.AverageRating = &submissions, &uniqueCustomers, average
	out.FollowUpAllowed, out.NewUnresolved = &followUp, &unresolved

	rows, err := tx.Query(ctx, `SELECT rating,count(*) FROM public.platform_admin_feedback_v1
		WHERE submitted_at >= $1 AND submitted_at < $2 AND rating IS NOT NULL GROUP BY rating ORDER BY rating`, q.From, q.To)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var item FeedbackRatingCount
		if err := rows.Scan(&item.Rating, &item.Count); err != nil {
			rows.Close()
			return out, err
		}
		out.RatingDistribution = append(out.RatingDistribution, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()

	for _, target := range []struct {
		column string
		items  *[]FeedbackCount
	}{
		{"category", &out.CategoryDistribution},
		{"source", &out.SourceDistribution},
	} {
		rows, err = tx.Query(ctx, `SELECT `+target.column+`,count(*) FROM public.platform_admin_feedback_v1
			WHERE submitted_at >= $1 AND submitted_at < $2 GROUP BY 1 ORDER BY count(*) DESC,1 LIMIT 16`, q.From, q.To)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var item FeedbackCount
			if err := rows.Scan(&item.Key, &item.Count); err != nil {
				rows.Close()
				return out, err
			}
			*target.items = append(*target.items, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return out, err
		}
		rows.Close()
	}

	rows, err = tx.Query(ctx, `SELECT date_trunc($3,submitted_at AT TIME ZONE $4) AT TIME ZONE $4,count(*)
		FROM public.platform_admin_feedback_v1 WHERE submitted_at >= $1 AND submitted_at < $2
		GROUP BY 1 ORDER BY 1 LIMIT 367`, q.From, q.To, q.Bucket, businessTimeZone)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item FeedbackTrendBucket
		if err := rows.Scan(&item.At, &item.Count); err != nil {
			return out, err
		}
		item.At = inBusinessZone(item.At)
		out.Trend = append(out.Trend, item)
	}
	return out, rows.Err()
}

func feedbackFilterArgs(q feedbackQuery) []any {
	var rating any
	if q.Rating != nil {
		rating = *q.Rating
	}
	var followUp any
	if q.FollowUp != nil {
		followUp = *q.FollowUp
	}
	return []any{q.From, q.To, q.Category, rating, followUp, q.Status}
}

const feedbackListFilter = ` WHERE submitted_at >= $1 AND submitted_at < $2
 AND ($3='' OR category=$3)
 AND ($4::int IS NULL OR rating=$4)
 AND ($5::boolean IS NULL OR allow_follow_up=$5)
 AND ($6='' OR status=$6) `

func readFeedbackList(ctx context.Context, tx pgx.Tx, q feedbackQuery) (FeedbackPageResult, error) {
	out := FeedbackPageResult{Availability: "available", AppliedStatus: q.Status, Items: []FeedbackItem{}, Limit: q.Limit, Offset: q.Offset}
	args := feedbackFilterArgs(q)
	var total int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.platform_admin_feedback_v1`+feedbackListFilter, args...).Scan(&total); err != nil {
		return out, err
	}
	out.Total = &total
	rows, err := tx.Query(ctx, `SELECT feedback_id::text,submitted_at,category,rating,message,allow_follow_up,status,source,
		user_id::text,full_name,email_masked,phone_masked,workspace_id::text,workspace_name,
		(SELECT coalesce(jsonb_agg(p.value),'[]'::jsonb) FROM
			(SELECT e.value FROM jsonb_array_elements(plan_summary) AS e(value) LIMIT 20) p)
		FROM public.platform_admin_feedback_v1`+feedbackListFilter+`
		ORDER BY submitted_at DESC,feedback_id DESC LIMIT $7 OFFSET $8`, append(args, q.Limit+1, q.Offset)...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item FeedbackItem
		var planJSON []byte
		if err := rows.Scan(&item.ID, &item.SubmittedAt, &item.Category, &item.Rating, &item.Message, &item.AllowFollowUp,
			&item.Status, &item.Source, &item.CustomerID, &item.CustomerName, &item.EmailMasked, &item.PhoneMasked,
			&item.WorkspaceID, &item.WorkspaceName, &planJSON); err != nil {
			return out, err
		}
		item.PlanSummary = []CustomerSubscription{}
		if err := json.Unmarshal(planJSON, &item.PlanSummary); err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Items) > q.Limit {
		out.HasMore = true
		out.Items = out.Items[:q.Limit]
	}
	return out, nil
}

var surveyCohorts = map[string]bool{
	"feedback_followup": true,
	"low_rating":        true,
	"active_studio":     true,
	"new_customer":      true,
	"paying_customer":   true,
}

func parseSurveyQuery(values url.Values, now time.Time) (surveyQuery, error) {
	q := surveyQuery{To: now.UTC(), Limit: 25}
	for key, entries := range values {
		if len(entries) != 1 || entries[0] == "" {
			return q, errors.New("invalid survey query")
		}
		switch key {
		case "channel", "cohort", "from", "to", "limit", "offset":
		default:
			return q, errors.New("invalid survey query")
		}
	}
	q.Channel = values.Get("channel")
	q.Cohort = values.Get("cohort")
	var err error
	if raw := values.Get("to"); raw != "" {
		q.To, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, err
		}
	}
	q.From = q.To.Add(-24 * time.Hour)
	if raw := values.Get("from"); raw != "" {
		q.From, err = time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return q, err
		}
	}
	if raw := values.Get("limit"); raw != "" {
		q.Limit, err = strconv.Atoi(raw)
		if err != nil {
			return q, err
		}
	}
	if raw := values.Get("offset"); raw != "" {
		q.Offset, err = strconv.Atoi(raw)
		if err != nil {
			return q, err
		}
	}
	q.From, q.To = q.From.UTC().Truncate(time.Microsecond), q.To.UTC().Truncate(time.Microsecond)
	if q.Channel != "email" && q.Channel != "phone" {
		return q, errors.New("invalid survey channel")
	}
	if !surveyCohorts[q.Cohort] {
		return q, errors.New("invalid survey cohort")
	}
	if q.From.IsZero() || !q.To.After(q.From) || q.To.Sub(q.From) > 366*24*time.Hour || q.To.After(now.UTC().Add(time.Minute)) || q.Limit < 1 || q.Limit > 100 || q.Offset < 0 || q.Offset > 10000 {
		return q, errors.New("survey query exceeds bounds")
	}
	return q, nil
}

func isSurveyRoute(route string) bool { return route == "survey-contacts" }

type surveyRepository interface {
	AdminSurveyCandidates(context.Context, surveyQuery) (SurveyContactPage, error)
}

func (h *handler) serveSurvey(w http.ResponseWriter, r *http.Request, subject string, now time.Time) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		h.surveyInvalidQuery(w, r, subject)
		return
	}
	q, err := parseSurveyQuery(values, now)
	if err != nil {
		h.surveyInvalidQuery(w, r, subject)
		return
	}
	auditQuery := &query{From: q.From, To: q.To, Limit: q.Limit, Offset: q.Offset}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "survey-contacts", Outcome: "allowed", Query: auditQuery}); err != nil {
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	repo, ok := h.repo.(surveyRepository)
	if !ok {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: "survey-contacts", Outcome: "unavailable", Query: auditQuery})
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	page, err := repo.AdminSurveyCandidates(ctx, q)
	if err != nil {
		_ = h.audit(r.Context(), auditRecord{Subject: subject, Route: "survey-contacts", Outcome: "unavailable", Query: auditQuery})
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_DATA_UNAVAILABLE")
		return
	}
	if q.Cohort != "active_studio" || page.Availability != "available" || len(page.Items) == 0 {
		if q.Cohort != "active_studio" {
			page.EvaluatedCandidates = len(page.Items)
		}
		writeJSON(w, http.StatusOK, page)
		return
	}
	page = h.filterActiveStudioSurvey(ctx, q, page)
	writeJSON(w, http.StatusOK, page)
}

func (h *handler) surveyInvalidQuery(w http.ResponseWriter, r *http.Request, subject string) {
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "survey-contacts", Outcome: "invalid_request"}); err != nil {
		writeError(w, http.StatusServiceUnavailable, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	writeError(w, http.StatusBadRequest, "PLATFORM_ADMIN_INVALID_QUERY")
}

func unknownSurveyPage(q surveyQuery, source SurveyContactPage, reason string) SurveyContactPage {
	return SurveyContactPage{
		Availability:      "unknown",
		Reason:            reason,
		Window:            window{q.From, q.To},
		Channel:           q.Channel,
		Cohort:            q.Cohort,
		Items:             []SurveyContact{},
		Limit:             q.Limit,
		Offset:            q.Offset,
		HasMoreCandidates: source.HasMoreCandidates,
	}
}

func (h *handler) filterActiveStudioSurvey(ctx context.Context, q surveyQuery, page SurveyContactPage) SurveyContactPage {
	if h.analytics == nil {
		return unknownSurveyPage(q, page, "studio_activity_unavailable")
	}
	ids := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		ids = append(ids, item.UserID)
	}
	report, err := h.analytics.UserActivity(ctx, ids, q.From, q.To)
	if err != nil || report.Availability != "available" {
		return unknownSurveyPage(q, page, "studio_activity_unavailable")
	}
	if report.From.IsZero() || report.To.IsZero() || !report.From.Equal(q.From) || !report.To.Equal(q.To) {
		return unknownSurveyPage(q, page, "studio_activity_window_mismatch")
	}
	byID := make(map[string]*bool, len(report.Items))
	for _, item := range report.Items {
		if _, exists := byID[item.UserID]; exists {
			return unknownSurveyPage(q, page, "studio_activity_incomplete")
		}
		byID[item.UserID] = item.ActiveInWindow
	}
	filtered := make([]SurveyContact, 0, len(page.Items))
	for _, candidate := range page.Items {
		active, ok := byID[candidate.UserID]
		if !ok || active == nil {
			return unknownSurveyPage(q, page, "studio_activity_incomplete")
		}
		if *active {
			filtered = append(filtered, candidate)
		}
	}
	page.Items = filtered
	page.EvaluatedCandidates = len(ids)
	page.Reason = ""
	return page
}

func surveyRead(ctx context.Context, p *pgRepository, q surveyQuery) (out SurveyContactPage, err error) {
	if _, err = parseSurveyQuery(url.Values{
		"channel": {q.Channel}, "cohort": {q.Cohort},
		"from": {q.From.Format(time.RFC3339Nano)}, "to": {q.To.Format(time.RFC3339Nano)},
		"limit": {strconv.Itoa(q.Limit)}, "offset": {strconv.Itoa(q.Offset)},
	}, time.Now().UTC()); err != nil {
		return out, err
	}
	tx, err := p.read.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	out, err = readSurveyCandidates(ctx, tx, q)
	if err != nil {
		return out, err
	}
	return out, tx.Commit(ctx)
}

func (p *pgRepository) AdminSurveyCandidates(ctx context.Context, q surveyQuery) (SurveyContactPage, error) {
	return surveyRead(ctx, p, q)
}

func readSurveyCandidates(ctx context.Context, tx pgx.Tx, q surveyQuery) (SurveyContactPage, error) {
	out := SurveyContactPage{
		Availability: "available", Window: window{q.From, q.To}, Channel: q.Channel, Cohort: q.Cohort,
		Items: []SurveyContact{}, Limit: q.Limit, Offset: q.Offset,
	}
	condition := ""
	switch q.Cohort {
	case "feedback_followup":
		condition = ` AND EXISTS (SELECT 1 FROM public.platform_admin_feedback_v1 f WHERE f.user_id=s.user_id AND f.submitted_at >= $1 AND f.submitted_at < $2 AND f.allow_follow_up) `
	case "low_rating":
		condition = ` AND EXISTS (SELECT 1 FROM public.platform_admin_feedback_v1 f WHERE f.user_id=s.user_id AND f.submitted_at >= $1 AND f.submitted_at < $2 AND f.allow_follow_up AND f.rating BETWEEN 1 AND 2) `
	case "active_studio":
		condition = ` AND $1::timestamptz IS NOT NULL AND $2::timestamptz IS NOT NULL `
	case "new_customer":
		condition = ` AND s.signup_at >= $1 AND s.signup_at < $2 `
	case "paying_customer":
		condition = ` AND EXISTS (SELECT 1 FROM public.platform_admin_revenue_v1 r WHERE r.user_id=s.user_id AND ` + paidEvidence + ` AND r.paid_at >= $1 AND r.paid_at < $2) `
	default:
		return out, errors.New("unsupported survey cohort")
	}
	rows, err := tx.Query(ctx, `SELECT s.user_id::text,s.full_name,s.email_masked,s.phone_masked,s.signup_at,s.consent_updated_at,
		(SELECT coalesce(jsonb_agg(p.value),'[]'::jsonb) FROM (SELECT e.value FROM jsonb_array_elements(s.current_subscriptions) AS e(value) LIMIT 20) p),
		s.last_paid_at
		FROM public.platform_admin_survey_eligible_v1 s
		WHERE s.channel=$3`+condition+`
		ORDER BY s.user_id LIMIT $4 OFFSET $5`, q.From, q.To, q.Channel, q.Limit+1, q.Offset)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item SurveyContact
		var subscriptions []byte
		if err := rows.Scan(&item.UserID, &item.Name, &item.EmailMasked, &item.PhoneMasked, &item.SignupAt, &item.ConsentUpdatedAt, &subscriptions, &item.LastPaidAt); err != nil {
			return out, err
		}
		item.CurrentSubscriptions = []CustomerSubscription{}
		if err := json.Unmarshal(subscriptions, &item.CurrentSubscriptions); err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Items) > q.Limit {
		out.HasMoreCandidates = true
		out.Items = out.Items[:q.Limit]
	}
	return out, nil
}
