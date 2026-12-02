package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/pkg/financeexport"
)

const financeScope = "admin.finance.read"
const financeZone = "Asia/Ho_Chi_Minh"

var financeParams = map[string]string{
	"cash":           "from to bucket population",
	"movements":      "from to kind provenance merchant_id limit offset",
	"review-items":   "status limit offset",
	"claims":         "state limit offset",
	"receipts":       "from to status limit offset",
	"tenant-classes": "limit offset",
	"abandonment":    "from to",
}

func financeRouteOf(path string) (report, format, label string) {
	name, ok := strings.CutPrefix(path, adminPrefix+"finance/")
	if !ok {
		return "", "", ""
	}
	report, format, export := strings.Cut(name, ".")
	if _, ok := financeParams[report]; !ok {
		return "", "", ""
	}
	label = "finance-" + report
	if export {
		if (report != "cash" && report != "movements") || (format != "csv" && format != "xlsx" && format != "pdf") {
			return "", "", ""
		}
		label += "-export"
	}
	return
}

type financeQuery struct {
	businessQuery
	population, kind, provenance, merchant, state string
}

func parseFinanceQuery(report, raw string, now time.Time) (financeQuery, error) {
	q := financeQuery{}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return q, err
	}
	allowed := " " + financeParams[report] + " "
	for key, values := range values {
		if !strings.Contains(allowed, " "+key+" ") || len(values) != 1 || values[0] == "" {
			return q, errors.New("invalid finance parameter")
		}
	}
	q.population = values.Get("population")
	if q.population == "" {
		q.population = "customer"
	}
	q.kind, q.provenance = values.Get("kind"), values.Get("provenance")
	if !classificationFilter(q.population, "customer", "all") ||
		!classificationFilter(q.kind, "settlement", "refund") ||
		!classificationFilter(q.provenance, "payos_webhook", "payos_reconcile", "momo_ipn", "bank_statement_reconciliation", "legacy_backfill") {
		return q, errors.New("invalid finance filter")
	}
	if rawID := values.Get("merchant_id"); rawID != "" {
		var ok bool
		q.merchant, ok = canonicalUUID(rawID)
		if !ok {
			return q, errors.New("invalid merchant ID")
		}
	}
	q.state = values.Get("status")
	valid := true
	switch report {
	case "claims":
		q.state = values.Get("state")
		valid = classificationFilter(q.state, "proposed", "approved", "rejected")
	case "review-items":
		valid = classificationFilter(q.state, "open", "resolved")
	case "receipts":
		valid = classificationFilter(q.state, "pending_render", "issued")
	}
	if !valid {
		return q, errors.New("invalid finance state")
	}
	for _, key := range []string{"population", "kind", "provenance", "merchant_id", "state", "status"} {
		values.Del(key)
	}
	q.businessQuery, err = parseBusinessQuery(values, now)
	return q, err
}

func financeAuditQuery(report string, q financeQuery) *query {
	switch report {
	case "claims", "review-items", "tenant-classes":
		return nil
	case "cash", "abandonment":
		q.Limit, q.Offset = 1, 0
	}
	return &query{From: q.From, To: q.To, Limit: q.Limit, Offset: q.Offset}
}

type financeReader interface {
	FinanceReport(context.Context, string, financeQuery, bool) (any, error)
}

func (h *handler) serveFinance(w http.ResponseWriter, r *http.Request, subject, report, format, label string, now time.Time) {
	a := auditRecord{Subject: subject, Route: label, Outcome: "invalid_request"}
	finish := func(status int, code string) {
		if err := h.audit(r.Context(), a); err != nil {
			writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
			return
		}
		writeError(w, status, code)
	}
	q, err := parseFinanceQuery(report, r.URL.RawQuery, now)
	if err == nil {
		a.Query = financeAuditQuery(report, q)
	}
	if !h.cfg.routeAllowed(subject, label) {
		a.Outcome = "denied"
		finish(403, "PLATFORM_ADMIN_INSUFFICIENT_SCOPE")
		return
	}
	if err != nil {
		finish(400, "PLATFORM_ADMIN_INVALID_QUERY")
		return
	}
	a.Outcome = "unavailable"
	reader, ok := h.repo.(financeReader)
	if !ok {
		finish(503, "PLATFORM_ADMIN_REPORT_UNAVAILABLE")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	result, err := reader.FinanceReport(ctx, report, q, format != "")
	if err != nil {
		finish(503, "PLATFORM_ADMIN_REPORT_UNAVAILABLE")
		return
	}
	var data []byte
	var mime string
	if format != "" {
		data, mime, err = renderFinanceExport(report, format, result)
		if errors.Is(err, errFinanceExportTooLarge) {
			a.Outcome = "invalid_request"
			finish(422, "EXPORT_TOO_LARGE")
			return
		}
		if err != nil {
			finish(503, "PLATFORM_ADMIN_REPORT_UNAVAILABLE")
			return
		}
	}
	a.Outcome = "allowed"
	if err := h.audit(r.Context(), a); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if format == "" {
		writeJSON(w, 200, result)
		return
	}
	writeFinanceExport(w, report, format, mime, q, data)
}

type cashAmounts struct {
	Gross       int64 `json:"gross_vnd"`
	Refunds     int64 `json:"refunds_vnd"`
	Settlements int64 `json:"settlement_count"`
	RefundCount int64 `json:"refund_count"`
}
type cashTotals struct {
	cashAmounts
	Net    int64 `json:"net_vnd"`
	Payers int64 `json:"paying_merchants"`
}
type cashPoint struct {
	At time.Time `json:"at"`
	cashTotals
}
type cashReviews struct {
	Total      int64 `json:"total"`
	Unassigned int64 `json:"unassigned"`
}
type cashQuality struct {
	Provenance  map[string]int64 `json:"by_provenance"`
	TimeSource  map[string]int64 `json:"by_effective_time_source"`
	Beneficiary map[string]int64 `json:"by_beneficiary_match"`
	Reviews     cashReviews      `json:"open_review_items"`
}
type cashReport struct {
	Window     window                 `json:"window"`
	Bucket     string                 `json:"bucket"`
	TimeZone   string                 `json:"time_zone"`
	ObservedAt time.Time              `json:"observed_at"`
	Currency   string                 `json:"currency"`
	Series     []cashPoint            `json:"series"`
	Totals     cashTotals             `json:"totals"`
	Excluded   map[string]cashAmounts `json:"excluded"`
	Quality    cashQuality            `json:"quality"`
}

func (p *pgRepository) FinanceReport(ctx context.Context, report string, q financeQuery, export bool) (any, error) {
	return businessRead(ctx, p, q.businessQuery, func(ctx context.Context, tx pgx.Tx, _ businessQuery) (any, error) {
		switch report {
		case "cash":
			return readFinanceCash(ctx, tx, q)
		case "abandonment":
			return readFinanceAbandonment(ctx, tx, q)
		default:
			return readFinanceList(ctx, tx, report, q, export)
		}
	})
}

const cashAggregates = `COALESCE(sum(amount_vnd) FILTER (WHERE kind='settlement'),0)::bigint,
 COALESCE(sum(amount_vnd) FILTER (WHERE kind='refund'),0)::bigint,
 count(*) FILTER (WHERE kind='settlement'), count(*) FILTER (WHERE kind='refund')`

func cashDest(a *cashAmounts) []any {
	return []any{&a.Gross, &a.Refunds, &a.Settlements, &a.RefundCount}
}

func readFinanceCash(ctx context.Context, tx pgx.Tx, q financeQuery) (cashReport, error) {
	out := cashReport{Window: window{q.From, q.To}, Bucket: q.Bucket, TimeZone: financeZone, Currency: "VND",
		Series: []cashPoint{}, Excluded: map[string]cashAmounts{"internal": {}, "test": {}, "demo": {}},
		Quality: cashQuality{Provenance: map[string]int64{}, TimeSource: map[string]int64{}, Beneficiary: map[string]int64{}}}
	const movements = ` FROM public.platform_admin_finance_movements_v1 WHERE effective_at >= $1 AND effective_at < $2`
	const population = ` AND ($3 = 'all' OR classification='customer')`
	const payers = `, count(DISTINCT merchant_id) FILTER (WHERE kind='settlement')`
	err := tx.QueryRow(ctx, `SELECT transaction_timestamp(),`+cashAggregates+payers+movements+population, q.From, q.To, q.population).
		Scan(append([]any{&out.ObservedAt}, append(cashDest(&out.Totals.cashAmounts), &out.Totals.Payers)...)...)
	if err != nil {
		return out, err
	}
	out.ObservedAt = out.ObservedAt.UTC()
	out.Totals.Net = out.Totals.Gross - out.Totals.Refunds
	rows, err := tx.Query(ctx, `SELECT date_trunc($4,effective_at,'Asia/Ho_Chi_Minh'),`+cashAggregates+payers+movements+population+` GROUP BY 1 ORDER BY 1`, q.From, q.To, q.population, q.Bucket)
	if err != nil {
		return out, err
	}
	err = scanFinanceRows(rows, func() error {
		var point cashPoint
		if err := rows.Scan(append([]any{&point.At}, append(cashDest(&point.cashAmounts), &point.Payers)...)...); err != nil {
			return err
		}
		point.At = point.At.In(time.FixedZone(financeZone, 7*60*60))
		point.Net = point.Gross - point.Refunds
		out.Series = append(out.Series, point)
		return nil
	})
	if err != nil {
		return out, err
	}
	rows, err = tx.Query(ctx, `SELECT classification,`+cashAggregates+movements+` AND classification IN ('internal','test','demo') GROUP BY 1`, q.From, q.To)
	if err != nil {
		return out, err
	}
	err = scanFinanceRows(rows, func() error {
		var class string
		var a cashAmounts
		if err := rows.Scan(append([]any{&class}, cashDest(&a)...)...); err != nil {
			return err
		}
		out.Excluded[class] = a
		return nil
	})
	if err != nil {
		return out, err
	}
	rows, err = tx.Query(ctx, `SELECT provenance,effective_at_source,beneficiary_match,count(*)`+movements+population+` GROUP BY 1,2,3`, q.From, q.To, q.population)
	if err != nil {
		return out, err
	}
	err = scanFinanceRows(rows, func() error {
		var provenance, source, match string
		var n int64
		if err := rows.Scan(&provenance, &source, &match, &n); err != nil {
			return err
		}
		out.Quality.Provenance[provenance] += n
		out.Quality.TimeSource[source] += n
		out.Quality.Beneficiary[match] += n
		return nil
	})
	if err != nil {
		return out, err
	}
	err = tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE r.merchant_id IS NULL)
  FROM public.platform_admin_finance_review_items_v1 r
  LEFT JOIN public.platform_admin_finance_tenant_classes_v1 c USING (merchant_id)
  WHERE r.status='open' AND r.observed_at >= $1 AND r.observed_at < $2
    AND ($3='all' OR COALESCE(c.classification,'customer')='customer')`, q.From, q.To, q.population).
		Scan(&out.Quality.Reviews.Total, &out.Quality.Reviews.Unassigned)
	return out, err
}

func scanFinanceRows(rows pgx.Rows, scan func() error) error {
	defer rows.Close()
	for rows.Next() {
		if err := scan(); err != nil {
			return err
		}
	}
	return rows.Err()
}

type financeRate struct {
	Value       *float64 `json:"value"`
	Numerator   int64    `json:"numerator"`
	Denominator int64    `json:"denominator"`
}
type abandonmentReport struct {
	Created       int64       `json:"created"`
	Paid          int64       `json:"paid"`
	Pending       int64       `json:"pending"`
	Failed        int64       `json:"failed"`
	Cancelled     int64       `json:"cancelled"`
	Expired       int64       `json:"expired"`
	Rate          financeRate `json:"abandonment_rate"`
	ExcludedRails []string    `json:"excluded_rails"`
}

func readFinanceAbandonment(ctx context.Context, tx pgx.Tx, q financeQuery) (abandonmentReport, error) {
	out := abandonmentReport{ExcludedRails: []string{"bank_transfer"}}
	err := tx.QueryRow(ctx, `SELECT count(DISTINCT order_id), count(DISTINCT order_id) FILTER (WHERE status='paid'),
   count(DISTINCT order_id) FILTER (WHERE status='pending'), count(DISTINCT order_id) FILTER (WHERE status='failed'),
   count(DISTINCT order_id) FILTER (WHERE status='cancelled'), count(DISTINCT order_id) FILTER (WHERE status='expired')
 FROM public.platform_admin_revenue_v1 WHERE created_at >= $1 AND created_at < $2 AND provider IN ('payos','momo')`, q.From, q.To).
		Scan(&out.Created, &out.Paid, &out.Pending, &out.Failed, &out.Cancelled, &out.Expired)
	out.Rate.Numerator, out.Rate.Denominator = out.Created-out.Paid, out.Created
	if out.Created != 0 {
		value := float64(out.Rate.Numerator) / float64(out.Created)
		out.Rate.Value = &value
	}
	return out, err
}

type financeList struct {
	Items   []json.RawMessage `json:"items"`
	Limit   int               `json:"limit"`
	Offset  int               `json:"offset"`
	HasMore bool              `json:"has_more"`
}

func readFinanceList(ctx context.Context, tx pgx.Tx, report string, q financeQuery, export bool) (financeList, error) {
	var selection string
	var filters []any
	switch report {
	case "movements":
		selection = `SELECT movement_id,kind,order_id,merchant_id,amount_vnd,currency,effective_at,effective_at_source,
   provenance,channel,reference_masked,beneficiary_account_last4,beneficiary_match,claim_id,recorded_at,has_evidence,classification
   FROM public.platform_admin_finance_movements_v1
   WHERE effective_at >= $3 AND effective_at < $4 AND ($5='' OR kind=$5) AND ($6='' OR provenance=$6)
    AND (NULLIF($7,'')::uuid IS NULL OR merchant_id=NULLIF($7,'')::uuid)
   ORDER BY effective_at DESC,movement_id DESC`
		filters = []any{q.From, q.To, q.kind, q.provenance, q.merchant}
	case "review-items":
		selection = `SELECT review_item_id,kind,provider,order_id,merchant_id,amount_vnd,observed_at,status,resolved_at
   FROM public.platform_admin_finance_review_items_v1 WHERE ($3='' OR status=$3) ORDER BY observed_at DESC,review_item_id DESC`
		filters = []any{q.state}
	case "claims":
		selection = `SELECT claim_id,kind,order_id,merchant_id,amount_vnd,bank_effective_at,reference_masked,beneficiary_account_last4,state,proposed_at,decided_at,movement_id
   FROM public.platform_admin_finance_claims_v1 WHERE ($3='' OR state=$3) ORDER BY proposed_at DESC,claim_id DESC`
		filters = []any{q.state}
	case "receipts":
		selection = `SELECT receipt_id,kind,receipt_number,order_id,merchant_id,movement_id,related_receipt_id,status,issued_at,created_at
   FROM public.platform_admin_finance_receipts_v1 WHERE created_at >= $3 AND created_at < $4 AND ($5='' OR status=$5) ORDER BY created_at DESC,receipt_id DESC`
		filters = []any{q.From, q.To, q.state}
	case "tenant-classes":
		selection = `SELECT merchant_id,classification,set_at,version FROM public.platform_admin_finance_tenant_classes_v1 ORDER BY set_at DESC,merchant_id DESC`
	default:
		return financeList{}, errors.New("unknown finance report")
	}
	limit, offset := q.Limit, q.Offset
	if export {
		limit, offset = financeexport.MaxRows, 0
	}
	out := financeList{Items: []json.RawMessage{}, Limit: limit, Offset: offset}
	rows, err := tx.Query(ctx, `SELECT row_to_json(s) FROM (`+selection+` LIMIT $1 OFFSET $2) s`, append([]any{limit + 1, offset}, filters...)...)
	if err != nil {
		return out, err
	}
	err = scanFinanceRows(rows, func() error {
		var row json.RawMessage
		if err := rows.Scan(&row); err != nil {
			return err
		}
		out.Items = append(out.Items, row)
		return nil
	})
	if len(out.Items) > limit {
		out.HasMore = true
		out.Items = out.Items[:limit]
	}
	return out, err
}
