package main

import (
	"context"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// Group 3B read models: paid revenue by plan, estimated cost per tenant and plan, rate-card coverage, audit rows.
// Every read goes through the reviewed views only.

type reportsReader interface {
	AdminRevenuePlans(context.Context, businessQuery) (RevenuePlansResult, error)
	AdminTenantCostData(context.Context, businessQuery) (tenantCostData, error)
	AdminCostRateUsage(context.Context, businessQuery) ([]rateUsage, error)
	AdminAuditRows(context.Context, auditRowsQuery) (AuditRowsResult, error)
}

var _ reportsReader = (*pgRepository)(nil)

// ---- revenue by plan ------------------------------------------------------------------------------------------

type RevenuePlanRow struct {
	PlanCode      string `json:"plan_code"`
	ProductKind   string `json:"product_kind"`
	PaidCount     int64  `json:"paid_count"`
	TotalVND      int64  `json:"total_vnd"`
	RefundedCount int64  `json:"refunded_count"`
	RefundedVND   int64  `json:"refunded_vnd"`
	NetVND        int64  `json:"net_vnd"`
	// Units the paid orders of this row granted (photo = lượt tạo ảnh, video = lượt tạo video). Prices are VND; there is no
	// conversion between money, minutes and units.
	PhotoUnitsSold int64 `json:"photo_units_sold"`
	VideoUnitsSold int64 `json:"video_units_sold"`
}

// UnitsUsed is the net consumption of the unit wallets in the window (consumptions minus their refunds; clawbacks of a refunded
// purchase are not usage), over every tenant.
type UnitsUsed struct {
	Photo int64 `json:"photo_units"`
	Video int64 `json:"video_units"`
}

type RevenuePlansResult struct {
	Window      window           `json:"window"`
	TimeZone    string           `json:"time_zone"`
	PlanCode    string           `json:"plan_code"`
	ProductKind string           `json:"product_kind"`
	Items       []RevenuePlanRow `json:"items"`
	Totals      RevenuePlanRow   `json:"totals"`
	UnitsUsed   UnitsUsed        `json:"units_used"`
	ObservedAt  time.Time        `json:"observed_at"`
}

func (p *pgRepository) AdminRevenuePlans(c context.Context, q businessQuery) (RevenuePlansResult, error) {
	return businessRead(c, p, q, adminRevenuePlans)
}

// Same cohort as GET /revenue: orders with paid evidence and paid_at in [from,to). A refund counts only once its clawback
// finished (refund_state is then refunded), and net = paid - refunded.
func adminRevenuePlans(ctx context.Context, tx pgx.Tx, q businessQuery) (RevenuePlansResult, error) {
	out := RevenuePlansResult{Window: window{q.From, q.To}, TimeZone: businessTimeZone, PlanCode: q.PlanCode, ProductKind: q.ProductKind,
		Items: []RevenuePlanRow{}, ObservedAt: businessObservedAt(q)}
	out.Totals = RevenuePlanRow{PlanCode: "*", ProductKind: "*"}
	rows, err := tx.Query(ctx, `SELECT r.plan_code, r.product_kind, count(*), coalesce(sum(r.amount_vnd),0)::bigint,
 count(*) FILTER (WHERE r.refund_state = 'refunded'),
 coalesce(sum(r.refund_amount_vnd) FILTER (WHERE r.refund_state = 'refunded'),0)::bigint,
 coalesce(sum(u.photo_units),0)::bigint, coalesce(sum(u.video_units),0)::bigint
 FROM public.platform_admin_revenue_v1 r LEFT JOIN public.platform_admin_unit_sales_v1 u ON u.order_id = r.order_id
 WHERE `+paidEvidence+` AND r.paid_at >= $1 AND r.paid_at < $2
 AND ($3='' OR r.plan_code=$3) AND ($4='' OR r.product_kind=$4)
 GROUP BY r.plan_code, r.product_kind ORDER BY 4 DESC, r.plan_code LIMIT 500`, q.From, q.To, q.PlanCode, q.ProductKind)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var it RevenuePlanRow
		if err := rows.Scan(&it.PlanCode, &it.ProductKind, &it.PaidCount, &it.TotalVND, &it.RefundedCount, &it.RefundedVND, &it.PhotoUnitsSold, &it.VideoUnitsSold); err != nil {
			return out, err
		}
		it.NetVND = it.TotalVND - it.RefundedVND
		out.Items = append(out.Items, it)
		out.Totals.PaidCount += it.PaidCount
		out.Totals.TotalVND += it.TotalVND
		out.Totals.RefundedCount += it.RefundedCount
		out.Totals.RefundedVND += it.RefundedVND
		out.Totals.NetVND += it.NetVND
		out.Totals.PhotoUnitsSold += it.PhotoUnitsSold
		out.Totals.VideoUnitsSold += it.VideoUnitsSold
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	rows.Close()
	used, err := tx.Query(ctx, `SELECT unit_kind, coalesce(sum(CASE entry_kind WHEN 'consume' THEN amount ELSE -amount END),0)::bigint
 FROM public.platform_admin_unit_usage_v1 WHERE created_at >= $1 AND created_at < $2 GROUP BY unit_kind`, q.From, q.To)
	if err != nil {
		return out, err
	}
	defer used.Close()
	for used.Next() {
		var kind string
		var net int64
		if err := used.Scan(&kind, &net); err != nil {
			return out, err
		}
		if kind == "photo" {
			out.UnitsUsed.Photo = net
		} else if kind == "video" {
			out.UnitsUsed.Video = net
		}
	}
	return out, used.Err()
}

// ---- cost per tenant and plan ---------------------------------------------------------------------------------

type tenantCostRow struct {
	TenantID      string
	PlanCode      *string
	Sessions      int64
	EndedSessions int64
	LiveSeconds   float64
	Groups        []costGroup
	RevenueVND    float64 // net paid VND (paid minus refunded) of orders paid inside the window
}
type tenantCostData struct{ Tenants []tenantCostRow }

func (p *pgRepository) AdminTenantCostData(c context.Context, q businessQuery) (tenantCostData, error) {
	return businessRead(c, p, q, adminTenantCosts)
}

// maxCostTenants bounds one answer. ponytail: a window with more started tenants than this is cut (reported as truncated);
// narrow the window or add keyset paging if a real deployment gets there.
const maxCostTenants = 5000

func adminTenantCosts(ctx context.Context, tx pgx.Tx, q businessQuery) (tenantCostData, error) {
	var out tenantCostData
	index := map[string]int{}
	rows, err := tx.Query(ctx, `SELECT tenant_id::text, count(*), count(*) FILTER (WHERE e IS NOT NULL AND e >= s),
 coalesce(sum(extract(epoch FROM (e - s))) FILTER (WHERE e IS NOT NULL AND e >= s),0)::double precision
 FROM (SELECT tenant_id, stream_session_id, min(session_started_at) s, min(session_ended_at) e
       FROM public.platform_admin_session_costs_v1 WHERE session_started_at >= $1 AND session_started_at < $2
       GROUP BY tenant_id, stream_session_id) x
 GROUP BY tenant_id ORDER BY tenant_id LIMIT $3`, q.From, q.To, maxCostTenants)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var t tenantCostRow
		if err := rows.Scan(&t.TenantID, &t.Sessions, &t.EndedSessions, &t.LiveSeconds); err != nil {
			rows.Close()
			return out, err
		}
		index[t.TenantID] = len(out.Tenants)
		out.Tenants = append(out.Tenants, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(out.Tenants) == 0 {
		return out, err
	}
	groups, err := tx.Query(ctx, `SELECT tenant_id::text, cost_kind, provider, model, usage_source, count(*),
 count(input_tokens), coalesce(sum(input_tokens),0)::bigint, count(output_tokens), coalesce(sum(output_tokens),0)::bigint,
 count(characters), coalesce(sum(characters),0)::bigint, count(audio_ms), coalesce(sum(audio_ms),0)::bigint,
 count(seconds), coalesce(sum(seconds),0)::double precision
 FROM public.platform_admin_session_costs_v1
 WHERE cost_kind IS NOT NULL AND session_started_at >= $1 AND session_started_at < $2
 GROUP BY tenant_id, cost_kind, provider, model, usage_source ORDER BY tenant_id, cost_kind, provider, model, usage_source`, q.From, q.To)
	if err != nil {
		return out, err
	}
	for groups.Next() {
		var tenant string
		var g costGroup
		if err := groups.Scan(&tenant, &g.Kind, &g.Provider, &g.Model, &g.UsageSource, &g.Events, &g.InputN, &g.Input, &g.OutputN, &g.Output,
			&g.CharsN, &g.Chars, &g.AudioN, &g.Audio, &g.SecondsN, &g.Seconds); err != nil {
			groups.Close()
			return out, err
		}
		if i, ok := index[tenant]; ok {
			out.Tenants[i].Groups = append(out.Tenants[i].Groups, g)
		}
	}
	groups.Close()
	if err := groups.Err(); err != nil {
		return out, err
	}
	rev, err := tx.Query(ctx, `SELECT r.merchant_id::text,
 coalesce(sum(r.amount_vnd - CASE WHEN r.refund_state = 'refunded' THEN coalesce(r.refund_amount_vnd,0) ELSE 0 END),0)::double precision
 FROM public.platform_admin_revenue_v1 r WHERE `+paidEvidence+` AND r.paid_at >= $1 AND r.paid_at < $2 GROUP BY r.merchant_id`, q.From, q.To)
	if err != nil {
		return out, err
	}
	for rev.Next() {
		var tenant string
		var amount float64
		if err := rev.Scan(&tenant, &amount); err != nil {
			rev.Close()
			return out, err
		}
		if i, ok := index[tenant]; ok {
			out.Tenants[i].RevenueVND = amount
		}
	}
	rev.Close()
	if err := rev.Err(); err != nil {
		return out, err
	}
	// The plan a tenant held: its latest paid plan order (not top-up) before the window ends.
	plans, err := tx.Query(ctx, `SELECT DISTINCT ON (r.merchant_id) r.merchant_id::text, r.plan_code
 FROM public.platform_admin_revenue_v1 r WHERE `+paidEvidence+` AND r.product_kind='plan' AND r.paid_at < $1
 ORDER BY r.merchant_id, r.paid_at DESC, r.order_id`, q.To)
	if err != nil {
		return out, err
	}
	defer plans.Close()
	for plans.Next() {
		var tenant, code string
		if err := plans.Scan(&tenant, &code); err != nil {
			return out, err
		}
		if i, ok := index[tenant]; ok {
			c := code
			out.Tenants[i].PlanCode = &c
		}
	}
	return out, plans.Err()
}

type TenantCost struct {
	TenantID         string                   `json:"tenant_id"`
	PlanCode         *string                  `json:"plan_code"`
	Sessions         int64                    `json:"sessions"`
	LiveSeconds      adminMeasuredValue       `json:"live_seconds"`
	Kinds            map[string]CostKindValue `json:"kinds"`
	TotalUSD         adminMeasuredValue       `json:"total_usd"`
	KnownUSD         *float64                 `json:"known_usd"`
	PerLiveMinuteUSD adminMeasuredValue       `json:"per_live_minute_usd"`
	MissingKinds     []string                 `json:"missing_kinds"`
	Avatar           AvatarCost               `json:"avatar"`
}

type PlanCost struct {
	PlanCode string             `json:"plan_code"` // "none" = no paid plan order found for the tenant
	Tenants  int                `json:"tenants"`
	Sessions int64              `json:"sessions"`
	TotalUSD adminMeasuredValue `json:"total_usd"`
	KnownUSD *float64           `json:"known_usd"`
	Avatar   AvatarCost         `json:"avatar"`
}

type AdminTenantCostsResult struct {
	Window       window             `json:"window"`
	RatesVersion *string            `json:"rates_version"`
	Currency     string             `json:"currency"`
	PlanSource   string             `json:"plan_source"`
	FX           CostFX             `json:"fx"`
	Summary      SessionCostSummary `json:"summary"`
	ByPlan       []PlanCost         `json:"by_plan"`
	Tenants      []TenantCost       `json:"tenants"`
	Total        int                `json:"total"`
	Truncated    bool               `json:"truncated"`
	Limit        int                `json:"limit"`
	Offset       int                `json:"offset"`
	NextOffset   *int               `json:"next_offset"`
	ObservedAt   time.Time          `json:"observed_at"`
}

// computeTenantCosts prices the tenants with the SAME rules as session costs (priceGroup/costKindResult/combine): pricing is
// linear in the quantities, so a tenant's aggregated groups price exactly like the sum of its sessions. A missing price,
// missing quantity or unmeasured live duration stays unknown/partial, never 0.
func computeTenantCosts(data tenantCostData, c *rateCard, q businessQuery) AdminTenantCostsResult {
	res := AdminTenantCostsResult{Window: window{q.From, q.To}, Currency: "USD", PlanSource: "latest_paid_plan_order_before_window_end",
		Tenants: []TenantCost{}, ByPlan: []PlanCost{}, Limit: q.Limit, Offset: q.Offset, ObservedAt: businessObservedAt(q),
		Truncated: len(data.Tenants) >= maxCostTenants}
	if c != nil {
		v := c.Version
		res.RatesVersion = &v
	}
	res.FX = costFX(c)
	all := make([]TenantCost, 0, len(data.Tenants))
	byKind := map[string][]adminMeasuredValue{}
	var totals []adminMeasuredValue
	type planAcc struct {
		tenants  int
		sessions int64
		avatar   avatarAcc
		totals   []adminMeasuredValue
		known    float64
		haveKnow bool
	}
	plans := map[string]*planAcc{}
	var knownSum float64
	haveKnown := false
	for _, t := range data.Tenants {
		tc := TenantCost{TenantID: t.TenantID, PlanCode: t.PlanCode, Sessions: t.Sessions, Kinds: map[string]CostKindValue{}, MissingKinds: []string{}}
		switch {
		case t.EndedSessions != t.Sessions:
			tc.LiveSeconds = unknownValue("session_not_ended_or_invalid_times")
		default:
			tc.LiveSeconds = measured(t.LiveSeconds)
		}
		var vals []adminMeasuredValue
		for _, kind := range costKinds {
			var groups []costGroup
			for _, g := range t.Groups {
				if g.Kind == kind {
					groups = append(groups, g)
				}
			}
			kv := costKindResult(c, kind, groups)
			tc.Kinds[kind] = kv
			vals = append(vals, kv.adminMeasuredValue)
			byKind[kind] = append(byKind[kind], kv.adminMeasuredValue)
			if kv.Availability != "available" {
				tc.MissingKinds = append(tc.MissingKinds, kind)
			}
		}
		tc.TotalUSD, tc.KnownUSD = combine(vals, "kinds_missing")
		tc.PerLiveMinuteUSD = perLiveMinute(tc.TotalUSD, tc.LiveSeconds)
		tc.Avatar = avatarCost(res.FX.UsdVnd, tc.Kinds[costKindAvatar], t.RevenueVND)
		all = append(all, tc)
		totals = append(totals, tc.TotalUSD)
		key := "none"
		if t.PlanCode != nil {
			key = *t.PlanCode
		}
		if plans[key] == nil {
			plans[key] = &planAcc{}
		}
		a := plans[key]
		a.tenants++
		a.sessions += t.Sessions
		a.totals = append(a.totals, tc.TotalUSD)
		a.avatar.add(tc.Kinds[costKindAvatar], t.RevenueVND)
		if tc.KnownUSD != nil {
			a.known += *tc.KnownUSD
			a.haveKnow = true
			knownSum += *tc.KnownUSD
			haveKnown = true
		}
	}
	sum := SessionCostSummary{Sessions: 0, ByKind: map[string]adminMeasuredValue{}, Margin: unknownValue("plan_price_basis_not_configured"),
		PerLiveMinuteUSD: unknownValue("not_computed_for_tenant_aggregate")}
	for _, t := range data.Tenants {
		sum.Sessions += int(t.Sessions)
	}
	sum.TotalUSD, sum.KnownUSD = combine(totals, "tenants_incomplete")
	if haveKnown {
		k := usd(knownSum)
		sum.KnownUSD = &k
		if sum.TotalUSD.Availability == "unknown" {
			sum.TotalUSD = partial("tenants_incomplete")
		}
	}
	for _, kind := range costKinds {
		sum.ByKind[kind], _ = combine(byKind[kind], "tenants_incomplete")
	}
	res.Summary = sum
	keys := make([]string, 0, len(plans))
	for k := range plans {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a := plans[k]
		pc := PlanCost{PlanCode: k, Tenants: a.tenants, Sessions: a.sessions}
		pc.Avatar = a.avatar.result(res.FX.UsdVnd)
		pc.TotalUSD, pc.KnownUSD = combine(a.totals, "tenants_incomplete")
		if a.haveKnow {
			kn := usd(a.known)
			pc.KnownUSD = &kn
			if pc.TotalUSD.Availability == "unknown" {
				pc.TotalUSD = partial("tenants_incomplete")
			}
		}
		res.ByPlan = append(res.ByPlan, pc)
	}
	// Largest known spend first, then tenant id: a stable order for paging.
	sort.SliceStable(all, func(i, j int) bool {
		a, b := 0.0, 0.0
		if all[i].KnownUSD != nil {
			a = *all[i].KnownUSD
		}
		if all[j].KnownUSD != nil {
			b = *all[j].KnownUSD
		}
		if a != b {
			return a > b
		}
		return all[i].TenantID < all[j].TenantID
	})
	res.Total = len(all)
	lo := min(q.Offset, len(all))
	hi := min(lo+q.Limit, len(all))
	res.Tenants = append(res.Tenants, all[lo:hi]...)
	if hi < len(all) {
		n := hi
		res.NextOffset = &n
	}
	return res
}

// ---- rate-card coverage ---------------------------------------------------------------------------------------

type rateUsage struct {
	Kind, Provider, Model string
	Events                int64
}

func (p *pgRepository) AdminCostRateUsage(c context.Context, q businessQuery) ([]rateUsage, error) {
	return businessRead(c, p, q, func(ctx context.Context, tx pgx.Tx, q businessQuery) ([]rateUsage, error) {
		rows, err := tx.Query(ctx, `SELECT cost_kind, provider, model, count(*) FROM public.platform_admin_session_costs_v1
 WHERE cost_kind IS NOT NULL AND session_started_at >= $1 AND session_started_at < $2
 GROUP BY cost_kind, provider, model ORDER BY cost_kind, provider, model LIMIT 500`, q.From, q.To)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []rateUsage
		for rows.Next() {
			var u rateUsage
			if err := rows.Scan(&u.Kind, &u.Provider, &u.Model, &u.Events); err != nil {
				return nil, err
			}
			out = append(out, u)
		}
		return out, rows.Err()
	})
}

type RateCoverageEntry struct {
	Kind     string `json:"kind"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Events   int64  `json:"events"`
	Priced   bool   `json:"priced"`
	// Needs names the rate-card fields the operator must supply (empty when priced).
	Needs []string `json:"needs"`
	// Template is the entry to paste into the matching list of LIVENTO_COST_RATES_FILE with the nulls replaced by prices.
	Template map[string]any `json:"template"`
}

type AdminCostRatesResult struct {
	Window       window              `json:"window"`
	RatesVersion *string             `json:"rates_version"`
	Configured   bool                `json:"configured"`
	Entries      []RateCoverageEntry `json:"entries"`
	Missing      int                 `json:"missing"`
	Notes        []string            `json:"notes"`
	ObservedAt   time.Time           `json:"observed_at"`
}

// rateEntry reports whether the card prices (kind, provider, model) and which fields a missing entry needs. The matching keys
// are exactly priceGroup's: LLM by provider+model, TTS and AVATAR by provider.
func rateEntry(c *rateCard, u rateUsage) RateCoverageEntry {
	e := RateCoverageEntry{Kind: u.Kind, Provider: u.Provider, Model: u.Model, Events: u.Events, Needs: []string{}}
	switch u.Kind {
	case costKindLLM:
		if c != nil {
			for _, r := range c.LLM {
				e.Priced = e.Priced || (r.Provider == u.Provider && r.Model == u.Model)
			}
		}
		e.Needs = []string{"input_per_1m_usd", "output_per_1m_usd"}
		e.Template = map[string]any{"provider": u.Provider, "model": u.Model, "input_per_1m_usd": nil, "output_per_1m_usd": nil}
	case costKindTTS:
		if c != nil {
			for _, r := range c.TTS {
				e.Priced = e.Priced || r.Provider == u.Provider
			}
		}
		e.Needs = []string{"per_1k_chars_usd OR per_audio_second_usd"}
		e.Template = map[string]any{"provider": u.Provider, "per_1k_chars_usd": nil}
	case costKindAvatar:
		if c != nil {
			for _, r := range c.Avatar {
				e.Priced = e.Priced || r.Provider == u.Provider
			}
		}
		e.Needs = []string{"per_minute_usd"}
		e.Template = map[string]any{"provider": u.Provider, "per_minute_usd": nil}
	default:
		e.Needs = []string{}
		e.Template = map[string]any{}
	}
	if e.Priced {
		e.Needs = []string{}
		e.Template = map[string]any{}
	}
	return e
}

func computeRateCoverage(usage []rateUsage, c *rateCard, q businessQuery) AdminCostRatesResult {
	res := AdminCostRatesResult{Window: window{q.From, q.To}, Configured: c != nil, Entries: []RateCoverageEntry{}, ObservedAt: businessObservedAt(q),
		Notes: []string{"Only kinds seen in the window are listed.", "LIVEKIT is never priced in this version (no measured egress source)."}}
	if c != nil {
		v := c.Version
		res.RatesVersion = &v
	}
	for _, u := range usage {
		e := rateEntry(c, u)
		if !e.Priced {
			res.Missing++
		}
		res.Entries = append(res.Entries, e)
	}
	return res
}

// ---- audit rows -----------------------------------------------------------------------------------------------

type auditRowsQuery struct {
	From, To time.Time
	Operator string
	Route    string
	Outcome  string
	Limit    int
	Offset   int
}

type AuditRow struct {
	ID         string     `json:"id"`
	RecordedAt time.Time  `json:"recorded_at"`
	SubjectID  *string    `json:"subject_id"`
	Route      string     `json:"route"`
	Outcome    string     `json:"outcome"`
	EventCount int        `json:"event_count"`
	WindowFrom *time.Time `json:"window_from"`
	WindowTo   *time.Time `json:"window_to"`
	PageLimit  *int       `json:"page_limit"`
	PageOffset *int       `json:"page_offset"`
}

type AuditRowsResult struct {
	Window     window     `json:"window"`
	Items      []AuditRow `json:"items"`
	Limit      int        `json:"limit"`
	Offset     int        `json:"offset"`
	HasMore    bool       `json:"has_more"`
	NextOffset *int       `json:"next_offset"`
	ObservedAt time.Time  `json:"observed_at"`
}

func (p *pgRepository) AdminAuditRows(ctx context.Context, q auditRowsQuery) (AuditRowsResult, error) {
	out := AuditRowsResult{Window: window{q.From, q.To}, Items: []AuditRow{}, Limit: q.Limit, Offset: q.Offset, ObservedAt: time.Now().UTC()}
	tx, err := p.read.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	// Newest first; one extra row says whether another page exists without a count over the whole log.
	rows, err := tx.Query(ctx, `SELECT id::text, recorded_at, subject_id, route, outcome, event_count, window_from, window_to, page_limit, page_offset
 FROM public.platform_admin_audit_rows_v1 WHERE recorded_at >= $1 AND recorded_at < $2
 AND ($3='' OR subject_id=$3) AND ($4='' OR route=$4) AND ($5='' OR outcome=$5)
 ORDER BY recorded_at DESC, id DESC LIMIT $6 OFFSET $7`, q.From, q.To, q.Operator, q.Route, q.Outcome, q.Limit+1, q.Offset)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var r AuditRow
		if err := rows.Scan(&r.ID, &r.RecordedAt, &r.SubjectID, &r.Route, &r.Outcome, &r.EventCount, &r.WindowFrom, &r.WindowTo, &r.PageLimit, &r.PageOffset); err != nil {
			return out, err
		}
		out.Items = append(out.Items, r)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Items) > q.Limit {
		out.Items, out.HasMore = out.Items[:q.Limit], true
		n := q.Offset + q.Limit
		out.NextOffset = &n
	}
	return out, nil
}
