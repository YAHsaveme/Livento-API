package main

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func parseBusinessQuery(values url.Values, now time.Time) (businessQuery, error) {
	q := businessQuery{To: now.UTC(), Bucket: "day", Limit: 25}
	for k, v := range values {
		if len(v) != 1 || v[0] == "" {
			return q, errors.New("invalid business query")
		}
		switch k {
		case "from", "to", "bucket", "limit", "offset", "search", "state", "plan", "account_kind", "organization_kind", "operating_scale":
		default:
			return q, errors.New("invalid business query")
		}
	}
	var err error
	if s := values.Get("to"); s != "" {
		q.To, err = time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return q, err
		}
	}
	q.From = q.To.Add(-24 * time.Hour)
	if s := values.Get("from"); s != "" {
		q.From, err = time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return q, err
		}
	}
	if s := values.Get("bucket"); s != "" {
		q.Bucket = s
	}
	if s := values.Get("limit"); s != "" {
		q.Limit, err = strconv.Atoi(s)
		if err != nil {
			return q, err
		}
	}
	if s := values.Get("offset"); s != "" {
		q.Offset, err = strconv.Atoi(s)
		if err != nil {
			return q, err
		}
	}
	q.Search = values.Get("search")
	q.State = values.Get("state")
	q.Plan = values.Get("plan")
	q.AccountKind, q.OrganizationKind, q.OperatingScale = values.Get("account_kind"), values.Get("organization_kind"), values.Get("operating_scale")
	if q.To.After(now.UTC().Add(time.Minute)) {
		return q, errors.New("future business window")
	}
	q.From, q.To = q.From.UTC().Truncate(time.Microsecond), q.To.UTC().Truncate(time.Microsecond)
	return q, validateBusinessQuery(q)
}
func validateBusinessQuery(q businessQuery) error {
	if !classificationFilter(q.AccountKind, "individual", "organization", "unknown") || !classificationFilter(q.OrganizationKind, "retail_shop", "business", "other", "unknown") || !classificationFilter(q.OperatingScale, "solo", "micro", "small", "medium", "large", "enterprise", "unknown") {
		return errors.New("invalid classification filter")
	}
	if q.From.IsZero() || !q.To.After(q.From) || q.To.Sub(q.From) > 366*24*time.Hour || q.Limit < 1 || q.Limit > 100 || q.Offset < 0 || q.Offset > 10000 || !utf8.ValidString(q.Search) || utf8.RuneCountInString(q.Search) > 120 || !utf8.ValidString(q.Plan) || utf8.RuneCountInString(q.Plan) > 120 || strings.ContainsRune(q.Search, 0) || strings.ContainsRune(q.Plan, 0) {
		return errors.New("business query exceeds bounds")
	}
	switch q.Bucket {
	case "day", "week", "month", "year":
	default:
		return errors.New("invalid bucket")
	}
	switch q.State {
	case "", "active", "inactive":
	default:
		return errors.New("invalid account state")
	}
	return nil
}
func classificationFilter(s string, allowed ...string) bool {
	if s == "" {
		return true
	}
	for _, v := range allowed {
		if s == v {
			return true
		}
	}
	return false
}
func businessSearchPattern(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s) + "%"
}
