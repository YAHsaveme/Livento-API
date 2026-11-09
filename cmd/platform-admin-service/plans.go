package main

// Group 3A: plan management by a platform administrator (list, create, update, activate/deactivate, checkout on/off).
// Default off (LIVENTO_PLATFORM_ADMIN_PLANS_ENABLED) with its own restricted database role. A plan change applies to FUTURE orders
// only: an order freezes price, minutes, photo units, video units and validity at checkout. The code never changes after creation.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	plansPath         = adminPrefix + "plans"
	plansRoute        = "plans"
	planCommandsRoute = "plan-commands"
	protectedPlanCode = "free" // the entitlement fallback of every tenant without a subscription
)

var planCodeRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,49}$`)

var (
	planInsertColumns = []string{"code", "name", "description", "amount_vnd", "original_amount_vnd", "billing_period_months", "billing_period_unit", "billing_period_count", "is_active", "is_featured", "checkout_enabled", "sort_order", "product_kind", "live_credit_minutes", "photo_units", "video_units", "credit_validity_seconds", "badge", "value_note", "cta_label", "benefit_groups", "entitlements", "eligibility_rank"}
	planUpdateColumns = []string{"name", "description", "amount_vnd", "original_amount_vnd", "billing_period_months", "billing_period_unit", "billing_period_count", "is_active", "is_featured", "checkout_enabled", "sort_order", "live_credit_minutes", "photo_units", "video_units", "credit_validity_seconds", "badge", "value_note", "cta_label", "benefit_groups", "eligibility_rank"}
)

var (
	errPlanNotFound = errors.New("plan not found")
	errPlanExists   = errors.New("plan code exists")
	errCopySource   = errors.New("entitlement source plan not found")
)

type planConflict struct{ current planView }

func (planConflict) Error() string { return "plan changed since it was read" }

type planInvalid struct{ field string }

func (e planInvalid) Error() string { return "invalid plan: " + e.field }

// planEntitlementsRequired: opening a plan whose entitlements miss keys every sellable plan carries would sell a plan that unlocks
// nothing. planLocked: a plan that subscriptions or orders reference keeps its eligibility tier and its price floor.
type planEntitlementsRequired struct{}

func (planEntitlementsRequired) Error() string { return "plan entitlements are missing required keys" }

type planLocked struct{ field string }

func (e planLocked) Error() string { return "field locked on a plan in use: " + e.field }

type benefitGroup struct {
	Title string   `json:"title"`
	Items []string `json:"items"`
}

type planView struct {
	Code               string         `json:"code"`
	Name               string         `json:"name"`
	Description        string         `json:"description"`
	AmountVND          int64          `json:"amount_vnd"`
	OriginalAmountVND  int64          `json:"original_amount_vnd"`
	ProductKind        string         `json:"product_kind"`
	BillingPeriodUnit  string         `json:"billing_period_unit"`
	BillingPeriodCount int            `json:"billing_period_count"`
	ValidityDays       int            `json:"validity_days"` // = billing_period_count when the unit is day, else 0 (not editable)
	LiveMinutes        int            `json:"live_minutes"`
	PhotoUnits         int            `json:"photo_units"`
	VideoUnits         int            `json:"video_units"`
	ValiditySeconds    *int64         `json:"validity_seconds"`
	BenefitGroups      []benefitGroup `json:"benefit_groups"`
	Badge              string         `json:"badge"`
	ValueNote          string         `json:"value_note"`
	CTALabel           string         `json:"cta_label"`
	IsActive           bool           `json:"is_active"`
	IsFeatured         bool           `json:"is_featured"`
	CheckoutEnabled    bool           `json:"checkout_enabled"`
	SortOrder          int            `json:"sort_order"`
	EligibilityRank    *int           `json:"eligibility_rank"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"` // the version token: send it back as expected_updated_at
	entitlementKeys    []string       // keys of the plan's entitlements object (never exposed)
}

// missingEntitlements reports whether have lacks any of the required keys.
func missingEntitlements(have, required []string) bool {
	set := map[string]bool{}
	for _, k := range have {
		set[k] = true
	}
	for _, k := range required {
		if !set[k] {
			return true
		}
	}
	return false
}

func effectiveRank(p planView) int {
	if p.EligibilityRank != nil {
		return *p.EligibilityRank
	}
	return p.SortOrder
}

// lockedField names the field of a change that a plan in use may not make ("" = none): its eligibility tier (the rank, or the
// sort order while no rank is set) and a price of zero.
func lockedField(cur, next planView) string {
	switch {
	case effectiveRank(cur) != effectiveRank(next) && cur.EligibilityRank == nil && next.EligibilityRank == nil:
		return "sort_order"
	case effectiveRank(cur) != effectiveRank(next):
		return "eligibility_rank"
	case next.AmountVND == 0 && cur.AmountVND != 0:
		return "amount_vnd"
	}
	return ""
}

type planList struct {
	Items []planView `json:"items"`
}

type planCreateInput struct {
	Code                 string         `json:"code"`
	Name                 string         `json:"name"`
	Description          string         `json:"description"`
	AmountVND            int64          `json:"amount_vnd"`
	OriginalAmountVND    *int64         `json:"original_amount_vnd"`
	ValidityDays         int            `json:"validity_days"`
	LiveMinutes          int            `json:"live_minutes"`
	PhotoUnits           int            `json:"photo_units"`
	VideoUnits           int            `json:"video_units"`
	BenefitGroups        []benefitGroup `json:"benefit_groups"`
	Badge                string         `json:"badge"`
	ValueNote            string         `json:"value_note"`
	CTALabel             string         `json:"cta_label"`
	IsFeatured           bool           `json:"is_featured"`
	SortOrder            int            `json:"sort_order"`
	EligibilityRank      *int           `json:"eligibility_rank"`
	CopyEntitlementsFrom string         `json:"copy_entitlements_from"`
}

type planPatchInput struct {
	ExpectedUpdatedAt *time.Time      `json:"expected_updated_at"`
	Name              *string         `json:"name"`
	Description       *string         `json:"description"`
	AmountVND         *int64          `json:"amount_vnd"`
	OriginalAmountVND *int64          `json:"original_amount_vnd"`
	ValidityDays      *int            `json:"validity_days"`
	LiveMinutes       *int            `json:"live_minutes"`
	PhotoUnits        *int            `json:"photo_units"`
	VideoUnits        *int            `json:"video_units"`
	BenefitGroups     *[]benefitGroup `json:"benefit_groups"`
	Badge             *string         `json:"badge"`
	ValueNote         *string         `json:"value_note"`
	CTALabel          *string         `json:"cta_label"`
	IsActive          *bool           `json:"is_active"`
	IsFeatured        *bool           `json:"is_featured"`
	CheckoutEnabled   *bool           `json:"checkout_enabled"`
	SortOrder         *int            `json:"sort_order"`
	EligibilityRank   *int            `json:"eligibility_rank"`
}

type planRepository interface {
	ListPlans(ctx context.Context) ([]planView, error)
	// CreatePlan inserts an inactive plan (checkout off) and its history row in one transaction.
	CreatePlan(ctx context.Context, plan planView, copyFrom, operator string) (planView, error)
	// UpdatePlan locks the row, refuses a stale expected version (planConflict), applies mutate and writes the history row
	// (before and after) in the same transaction.
	UpdatePlan(ctx context.Context, code string, expected time.Time, operator string, mutate func(planView) (planView, error)) (planView, error)
}

func plansRouteOf(path, method string) string {
	if path != plansPath && !strings.HasPrefix(path, plansPath+"/") {
		return ""
	}
	if method == http.MethodGet {
		return plansRoute
	}
	return planCommandsRoute
}

func trimmedLen(s string) int { return utf8.RuneCountInString(strings.TrimSpace(s)) }

// validatePlan checks the final shape of a plan (after a patch or at creation). It names the first offending field.
func validatePlan(p planView) error {
	switch {
	case !planCodeRE.MatchString(p.Code):
		return planInvalid{"code"}
	case trimmedLen(p.Name) < 1 || utf8.RuneCountInString(p.Name) > 120:
		return planInvalid{"name"}
	case utf8.RuneCountInString(p.Description) > 500:
		return planInvalid{"description"}
	case utf8.RuneCountInString(p.Badge) > 80 || utf8.RuneCountInString(p.CTALabel) > 80 || utf8.RuneCountInString(p.ValueNote) > 240:
		return planInvalid{"badge_value_note_or_cta_label"}
	case p.AmountVND < 0 || p.AmountVND > 1_000_000_000:
		return planInvalid{"amount_vnd"}
	case p.OriginalAmountVND < p.AmountVND || p.OriginalAmountVND > 1_000_000_000:
		return planInvalid{"original_amount_vnd"}
	case p.LiveMinutes < 0 || p.LiveMinutes > 525_600:
		return planInvalid{"live_minutes"}
	case p.PhotoUnits < 0 || p.PhotoUnits > 1_000_000:
		return planInvalid{"photo_units"}
	case p.VideoUnits < 0 || p.VideoUnits > 1_000_000:
		return planInvalid{"video_units"}
	case p.SortOrder < 0 || p.SortOrder > 100_000:
		return planInvalid{"sort_order"}
	case p.EligibilityRank != nil && (*p.EligibilityRank < 0 || *p.EligibilityRank > 100_000):
		return planInvalid{"eligibility_rank"}
	case p.BillingPeriodUnit == "day" && (p.BillingPeriodCount < 1 || p.BillingPeriodCount > 365):
		return planInvalid{"validity_days"}
	}
	if len(p.BenefitGroups) > 10 {
		return planInvalid{"benefit_groups"}
	}
	for _, g := range p.BenefitGroups {
		if trimmedLen(g.Title) < 1 || utf8.RuneCountInString(g.Title) > 80 || len(g.Items) > 10 {
			return planInvalid{"benefit_groups"}
		}
		for _, item := range g.Items {
			if trimmedLen(item) < 1 || utf8.RuneCountInString(item) > 160 {
				return planInvalid{"benefit_groups"}
			}
		}
	}
	// Minutes and units are lots that expire with the plan's validity: a plan that grants anything needs one.
	if (p.LiveMinutes > 0 || p.PhotoUnits > 0 || p.VideoUnits > 0) && (p.ValiditySeconds == nil || *p.ValiditySeconds <= 0) {
		return planInvalid{"validity_days"}
	}
	if p.CheckoutEnabled {
		switch {
		case !p.IsActive:
			return planInvalid{"checkout_enabled"}
		case p.AmountVND < 1000:
			return planInvalid{"amount_vnd"}
		case p.LiveMinutes == 0 && p.PhotoUnits == 0 && p.VideoUnits == 0:
			return planInvalid{"live_minutes"}
		}
	}
	if p.Code == protectedPlanCode && (!p.IsActive || p.CheckoutEnabled) {
		return planInvalid{"is_active"}
	}
	return nil
}

func setValidity(p *planView, days int) {
	p.BillingPeriodUnit, p.BillingPeriodCount, p.ValidityDays = "day", days, days
	seconds := int64(days) * 86400
	p.ValiditySeconds = &seconds
}

func (p planView) withDefaults() planView {
	if p.BenefitGroups == nil {
		p.BenefitGroups = []benefitGroup{}
	}
	return p
}

func applyPatch(cur planView, in planPatchInput) (planView, error) {
	p := cur
	if in.Name != nil {
		p.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		p.Description = *in.Description
	}
	if in.AmountVND != nil {
		p.AmountVND = *in.AmountVND
		if in.OriginalAmountVND == nil && p.OriginalAmountVND < p.AmountVND {
			p.OriginalAmountVND = p.AmountVND // the display price never sits below the charged price
		}
	}
	if in.OriginalAmountVND != nil {
		p.OriginalAmountVND = *in.OriginalAmountVND
	}
	if in.ValidityDays != nil {
		if cur.BillingPeriodUnit != "day" {
			return p, planInvalid{"validity_days"} // month and trial plans keep their period
		}
		setValidity(&p, *in.ValidityDays)
	}
	if in.LiveMinutes != nil {
		p.LiveMinutes = *in.LiveMinutes
	}
	if in.PhotoUnits != nil {
		p.PhotoUnits = *in.PhotoUnits
	}
	if in.VideoUnits != nil {
		p.VideoUnits = *in.VideoUnits
	}
	if in.BenefitGroups != nil {
		p.BenefitGroups = *in.BenefitGroups
	}
	if in.Badge != nil {
		p.Badge = *in.Badge
	}
	if in.ValueNote != nil {
		p.ValueNote = *in.ValueNote
	}
	if in.CTALabel != nil {
		p.CTALabel = *in.CTALabel
	}
	if in.IsActive != nil {
		p.IsActive = *in.IsActive
	}
	if in.IsFeatured != nil {
		p.IsFeatured = *in.IsFeatured
	}
	if in.CheckoutEnabled != nil {
		p.CheckoutEnabled = *in.CheckoutEnabled
	}
	if in.SortOrder != nil {
		p.SortOrder = *in.SortOrder
	}
	if in.EligibilityRank != nil {
		p.EligibilityRank = in.EligibilityRank
	}
	// Deactivating a plan also closes its sale: a hidden plan must not stay purchasable.
	if !p.IsActive {
		p.CheckoutEnabled = false
	}
	return p.withDefaults(), validatePlan(p)
}

func writePlanError(w http.ResponseWriter, status int, code, field string) {
	body := map[string]string{"code": code, "message": "Yêu cầu về gói không hợp lệ."}
	if field != "" {
		body["field"] = field
	}
	writeJSON(w, status, map[string]any{"error": body})
}

func (h *handler) plansEnabled() (planRepository, bool) {
	repo, ok := h.repo.(planRepository)
	return repo, ok && h.cfg.PlansEnabled
}

func (h *handler) plansAPI(w http.ResponseWriter, r *http.Request, subject, route string) {
	repo, ok := h.plansEnabled()
	if !ok {
		writeError(w, 404, "PLANS_UNAVAILABLE")
		return
	}
	// Fail closed before anything is read or written: the access is durable first.
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, plansPath), "/")
	switch {
	case rest == "" && r.Method == http.MethodGet && r.URL.RawQuery == "":
		h.listPlans(w, r, repo)
	case rest == "" && r.Method == http.MethodPost:
		h.createPlan(w, r, repo, subject)
	case rest != "" && !strings.Contains(rest, "/") && r.Method == http.MethodPatch:
		h.patchPlan(w, r, repo, subject, rest)
	default:
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
	}
}

func (h *handler) listPlans(w http.ResponseWriter, r *http.Request, repo planRepository) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	items, err := repo.ListPlans(ctx)
	if err != nil {
		writeError(w, 503, "PLANS_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, planList{Items: items})
}

func (h *handler) planWriteAllowed(w http.ResponseWriter, subject string) bool {
	if h.allowedCreditWrite(subject, h.now().UTC()) {
		return true
	}
	w.Header().Set("Retry-After", "60")
	writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
	return false
}

func (h *handler) createPlan(w http.ResponseWriter, r *http.Request, repo planRepository, subject string) {
	var in planCreateInput
	if !decodeStrictLimit(w, r, &in, 16<<10) {
		writePlanError(w, 400, "PLAN_INVALID", "body")
		return
	}
	p := planView{Code: in.Code, Name: strings.TrimSpace(in.Name), Description: in.Description, AmountVND: in.AmountVND,
		OriginalAmountVND: in.AmountVND, ProductKind: "plan", LiveMinutes: in.LiveMinutes, PhotoUnits: in.PhotoUnits, VideoUnits: in.VideoUnits,
		BenefitGroups: in.BenefitGroups, Badge: in.Badge, ValueNote: in.ValueNote, CTALabel: in.CTALabel, IsFeatured: in.IsFeatured,
		SortOrder: in.SortOrder, EligibilityRank: in.EligibilityRank}
	if in.OriginalAmountVND != nil {
		p.OriginalAmountVND = *in.OriginalAmountVND
	}
	if p.CTALabel == "" {
		p.CTALabel = "Mua gói"
	}
	if in.CopyEntitlementsFrom != "" && !planCodeRE.MatchString(in.CopyEntitlementsFrom) {
		writePlanError(w, 422, "PLAN_INVALID", "copy_entitlements_from")
		return
	}
	if in.ValidityDays < 1 { // a plan always has a validity
		writePlanError(w, 422, "PLAN_INVALID", "validity_days")
		return
	}
	setValidity(&p, in.ValidityDays)
	p = p.withDefaults() // created inactive with checkout off: opening the sale is a separate, deliberate update
	if err := validatePlan(p); err != nil {
		writePlanError(w, 422, "PLAN_INVALID", err.(planInvalid).field)
		return
	}
	if !h.planWriteAllowed(w, subject) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	created, err := repo.CreatePlan(ctx, p, in.CopyEntitlementsFrom, subject)
	switch {
	case errors.Is(err, errPlanExists):
		writePlanError(w, 409, "PLAN_CODE_EXISTS", "code")
	case errors.Is(err, errCopySource):
		writePlanError(w, 422, "PLAN_COPY_SOURCE_NOT_FOUND", "copy_entitlements_from")
	case isPlanInvalid(err):
		writePlanError(w, 422, "PLAN_INVALID", "")
	case err != nil:
		writeError(w, 503, "PLANS_UNAVAILABLE")
	default:
		writeJSON(w, 201, created)
	}
}

func isPlanInvalid(err error) bool {
	var invalid planInvalid
	return errors.As(err, &invalid)
}

func (h *handler) patchPlan(w http.ResponseWriter, r *http.Request, repo planRepository, subject, code string) {
	var in planPatchInput
	if !decodeStrictLimit(w, r, &in, 16<<10) || in.ExpectedUpdatedAt == nil || !planCodeRE.MatchString(code) {
		writePlanError(w, 400, "PLAN_INVALID", "body")
		return
	}
	if !h.planWriteAllowed(w, subject) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	updated, err := repo.UpdatePlan(ctx, code, in.ExpectedUpdatedAt.UTC().Truncate(time.Microsecond), subject, func(cur planView) (planView, error) {
		return applyPatch(cur, in)
	})
	var conflict planConflict
	var invalid planInvalid
	var locked planLocked
	var noEntitlements planEntitlementsRequired
	switch {
	case errors.As(err, &noEntitlements):
		writePlanError(w, 422, "PLAN_ENTITLEMENTS_REQUIRED", "entitlements")
	case errors.As(err, &locked):
		writePlanError(w, 422, "PLAN_IN_USE_FIELD_LOCKED", locked.field)
	case errors.Is(err, errPlanNotFound):
		writeError(w, 404, "PLAN_NOT_FOUND")
	case errors.As(err, &conflict):
		writeJSON(w, 409, map[string]any{"error": map[string]string{"code": "PLAN_VERSION_CONFLICT", "message": "Gói đã được thay đổi, hãy tải lại."}, "current": conflict.current})
	case errors.As(err, &invalid):
		writePlanError(w, 422, "PLAN_INVALID", invalid.field)
	case err != nil:
		writeError(w, 503, "PLANS_UNAVAILABLE")
	default:
		writeJSON(w, 200, updated)
	}
}

// ---- Postgres --------------------------------------------------------------------------------

const planSelect = `code, name, description, amount_vnd, original_amount_vnd, product_kind, billing_period_unit, billing_period_count,
 COALESCE(live_credit_minutes, 0), photo_units, video_units, credit_validity_seconds, benefit_groups, badge, value_note, cta_label,
 is_active, is_featured, checkout_enabled, sort_order, eligibility_rank, created_at, updated_at,
 ARRAY(SELECT jsonb_object_keys(entitlements))`

func scanPlan(row pgx.Row) (planView, error) {
	var p planView
	var groups []byte
	err := row.Scan(&p.Code, &p.Name, &p.Description, &p.AmountVND, &p.OriginalAmountVND, &p.ProductKind, &p.BillingPeriodUnit, &p.BillingPeriodCount,
		&p.LiveMinutes, &p.PhotoUnits, &p.VideoUnits, &p.ValiditySeconds, &groups, &p.Badge, &p.ValueNote, &p.CTALabel,
		&p.IsActive, &p.IsFeatured, &p.CheckoutEnabled, &p.SortOrder, &p.EligibilityRank, &p.CreatedAt, &p.UpdatedAt, &p.entitlementKeys)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errPlanNotFound
	}
	if err != nil {
		return p, err
	}
	if json.Unmarshal(groups, &p.BenefitGroups) != nil || p.BenefitGroups == nil {
		p.BenefitGroups = []benefitGroup{}
	}
	if p.BillingPeriodUnit == "day" {
		p.ValidityDays = p.BillingPeriodCount
	}
	return p, nil
}

func (p *pgRepository) plansPool() (*pgxpool.Pool, error) {
	if p.plans == nil {
		return nil, errors.New("plan management unavailable")
	}
	return p.plans, nil
}

func (p *pgRepository) ListPlans(ctx context.Context) ([]planView, error) {
	pool, err := p.plansPool()
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `SELECT `+planSelect+` FROM service_plans ORDER BY sort_order, code LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]planView, 0)
	for rows.Next() {
		plan, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, plan)
	}
	return out, rows.Err()
}

func planHistory(ctx context.Context, tx pgx.Tx, code, operator, action string, before *planView, after planView) error {
	var b any
	if before != nil {
		raw, _ := json.Marshal(before)
		b = string(raw)
	}
	a, _ := json.Marshal(after)
	_, err := tx.Exec(ctx, `INSERT INTO service_plan_history (plan_code, operator, action, before, after) VALUES ($1, $2, $3, $4::jsonb, $5::jsonb)`,
		code, operator, action, b, string(a))
	return err
}

func mapPlanDBError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23514", "22001", "22003": // a CHECK or size rule the application did not foresee
			return planInvalid{"constraint"}
		}
	}
	return err
}

func (p *pgRepository) CreatePlan(ctx context.Context, plan planView, copyFrom, operator string) (planView, error) {
	pool, err := p.plansPool()
	if err != nil {
		return plan, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return plan, err
	}
	defer tx.Rollback(ctx)
	groups, _ := json.Marshal(plan.BenefitGroups)
	var minutes any
	if plan.LiveMinutes > 0 {
		minutes = plan.LiveMinutes
	}
	rank := plan.EligibilityRank
	entitlements := `'{}'::jsonb`
	args := []any{plan.Code, plan.Name, plan.Description, plan.AmountVND, plan.OriginalAmountVND, plan.BillingPeriodCount, plan.IsFeatured, plan.SortOrder,
		minutes, plan.PhotoUnits, plan.VideoUnits, plan.ValiditySeconds, plan.Badge, plan.ValueNote, plan.CTALabel, string(groups), rank}
	if copyFrom != "" {
		var src []byte
		var srcRank *int
		if err := tx.QueryRow(ctx, `SELECT entitlements, eligibility_rank FROM service_plans WHERE code = $1`, copyFrom).Scan(&src, &srcRank); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return plan, errCopySource
			}
			return plan, err
		}
		args = append(args, string(src))
		entitlements = `$18::jsonb`
		if rank == nil {
			args[16] = srcRank
		}
	}
	created, err := scanPlan(tx.QueryRow(ctx, `
		INSERT INTO service_plans (code, name, description, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit, billing_period_count,
			is_active, is_featured, checkout_enabled, sort_order, product_kind, live_credit_minutes, photo_units, video_units, credit_validity_seconds,
			badge, value_note, cta_label, benefit_groups, entitlements, eligibility_rank)
		VALUES ($1, $2, $3, $4, $5, 0, 'day', $6, FALSE, $7, FALSE, $8, 'plan', $9, $10, $11, $12, $13, $14, $15, $16::jsonb, `+entitlements+`, $17)
		RETURNING `+planSelect, args...))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return plan, errPlanExists
		}
		return plan, mapPlanDBError(err)
	}
	if err := planHistory(ctx, tx, created.Code, operator, "create", nil, created); err != nil {
		return plan, err
	}
	return created, tx.Commit(ctx)
}

func (p *pgRepository) UpdatePlan(ctx context.Context, code string, expected time.Time, operator string, mutate func(planView) (planView, error)) (planView, error) {
	pool, err := p.plansPool()
	if err != nil {
		return planView{}, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return planView{}, err
	}
	defer tx.Rollback(ctx)
	cur, err := scanPlan(tx.QueryRow(ctx, `SELECT `+planSelect+` FROM service_plans WHERE code = $1 FOR UPDATE`, code))
	if err != nil {
		return planView{}, err
	}
	if !cur.UpdatedAt.Equal(expected) {
		return planView{}, planConflict{cur}
	}
	next, err := mutate(cur)
	if err != nil {
		return planView{}, err
	}
	if (next.IsActive && !cur.IsActive) || (next.CheckoutEnabled && !cur.CheckoutEnabled) {
		// The entitlement keys every sellable plan carries are the keys of the `month` plan.
		var required []string
		if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT ARRAY(SELECT jsonb_object_keys(entitlements)) FROM service_plans WHERE code = 'month'), ARRAY[]::text[])`).Scan(&required); err != nil {
			return planView{}, err
		}
		if missingEntitlements(cur.entitlementKeys, required) {
			return planView{}, planEntitlementsRequired{}
		}
	}
	if field := lockedField(cur, next); field != "" {
		var used bool
		if err := tx.QueryRow(ctx, `SELECT service_plan_in_use($1)`, code).Scan(&used); err != nil {
			return planView{}, err
		}
		if used {
			return planView{}, planLocked{field}
		}
	}
	groups, _ := json.Marshal(next.BenefitGroups)
	var minutes any
	if next.LiveMinutes > 0 {
		minutes = next.LiveMinutes
	}
	updated, err := scanPlan(tx.QueryRow(ctx, `
		UPDATE service_plans SET name=$2, description=$3, amount_vnd=$4, original_amount_vnd=$5, billing_period_unit=$6, billing_period_count=$7,
			is_active=$8, is_featured=$9, checkout_enabled=$10, sort_order=$11, live_credit_minutes=$12, photo_units=$13, video_units=$14, credit_validity_seconds=$15,
			badge=$16, value_note=$17, cta_label=$18, benefit_groups=$19::jsonb, eligibility_rank=$20
		WHERE code=$1 RETURNING `+planSelect, code, next.Name, next.Description, next.AmountVND, next.OriginalAmountVND, next.BillingPeriodUnit, next.BillingPeriodCount,
		next.IsActive, next.IsFeatured, next.CheckoutEnabled, next.SortOrder, minutes, next.PhotoUnits, next.VideoUnits, next.ValiditySeconds,
		next.Badge, next.ValueNote, next.CTALabel, string(groups), next.EligibilityRank))
	if err != nil {
		return planView{}, mapPlanDBError(err)
	}
	if err := planHistory(ctx, tx, code, operator, "update", &cur, updated); err != nil {
		return planView{}, err
	}
	return updated, tx.Commit(ctx)
}

// validatePlansRole mirrors validateAvatarRole: the DSN must be a login that is a member of the dedicated group role and holds
// exactly the granted columns on service_plans, SELECT/INSERT on the history, and nothing else.
func validatePlansRole(ctx context.Context, p *pgxpool.Pool) error {
	var safe bool
	err := p.QueryRow(ctx, `WITH r AS (SELECT * FROM pg_roles WHERE rolname=current_user)
 SELECT NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)
 AND current_user=session_user
 AND pg_has_role(current_user,'platform_admin_plans_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),'USAGE')
 AND NOT EXISTS (SELECT 1 FROM pg_roles x WHERE x.oid<>r.oid
  AND x.rolname<>'platform_admin_plans_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)
  AND pg_has_role(current_user,x.oid,'MEMBER'))
 AND NOT EXISTS (SELECT 1 FROM pg_namespace n WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'
  AND (has_schema_privilege(current_user,n.oid,'CREATE') OR n.nspowner=r.oid))
 AND NOT has_database_privilege(current_user,current_database(),'CREATE')
 AND has_table_privilege(current_user,'public.service_plans','SELECT')
 AND has_table_privilege(current_user,'public.service_plan_history','SELECT')
 AND has_table_privilege(current_user,'public.service_plan_history','INSERT')
 AND has_sequence_privilege(current_user,'public.service_plan_history_id_seq','USAGE')
 AND has_function_privilege(current_user,'public.service_plan_in_use(text)','EXECUTE')
 AND NOT has_table_privilege(current_user,'public.service_plans','INSERT,UPDATE')
 AND NOT EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid='public.service_plans'::regclass AND a.attnum>0 AND NOT a.attisdropped AND (
   has_column_privilege(current_user,a.attrelid,a.attnum,'INSERT') <> (a.attname = ANY($1::text[]))
   OR has_column_privilege(current_user,a.attrelid,a.attnum,'UPDATE') <> (a.attname = ANY($2::text[]))))
 AND NOT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%' AND c.relkind IN ('r','v','m','p','f','S') AND (
   c.relowner=r.oid OR (c.relkind<>'S' AND has_table_privilege(current_user,c.oid,'DELETE,TRUNCATE,REFERENCES,TRIGGER'))
   OR (c.relkind<>'S' AND (n.nspname<>'public' OR c.relname NOT IN ('service_plans','service_plan_history'))
       AND has_any_column_privilege(current_user,c.oid,'SELECT,INSERT,UPDATE'))
   OR (n.nspname='public' AND c.relname='service_plan_history' AND has_any_column_privilege(current_user,c.oid,'UPDATE'))
   OR (c.relkind='S' AND (n.nspname<>'public' OR c.relname<>'service_plan_history_id_seq')
       AND has_sequence_privilege(current_user,c.oid,'USAGE,SELECT,UPDATE'))
   OR (c.relkind='S' AND n.nspname='public' AND c.relname='service_plan_history_id_seq' AND has_sequence_privilege(current_user,c.oid,'SELECT,UPDATE'))))
 AND NOT EXISTS (SELECT 1 FROM pg_proc f JOIN pg_namespace n ON n.oid=f.pronamespace
  WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%' AND (f.proowner=r.oid OR (f.prosecdef AND f.oid<>to_regprocedure('public.service_plan_in_use(text)') AND has_function_privilege(current_user,f.oid,'EXECUTE')))) FROM r`,
		planInsertColumns, planUpdateColumns).Scan(&safe)
	if err != nil || !safe {
		return errors.New("unsafe plan management role")
	}
	return nil
}
