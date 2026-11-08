-- Group 1: hard switch to the 2026-11 catalog (10 sellable packs + admin-granted TRIAL; no top-ups).
-- Source of the numbers: LIVENTO_BangTinh_Gia_Final.xlsx, sheet "Bảng giá Web", section C.
--
-- Every pack is a product_kind='plan' row: settlement keeps applying a 30-day subscription period (day x 30)
-- exactly like the old plans, and ALSO grants a minute lot (live_credit_minutes) and a credit lot
-- (credit_granted), both valid credit_validity_seconds from payment. Buying again adds new lots (FEFO).
-- Old rows are only deactivated, never deleted: payment_orders and subscriptions still reference them.
-- 'free' stays active ON PURPOSE: it is the entitlement fallback for tenants without a subscription
-- (customer, ai-connector and platform-connector read it by code), but it is never checkout-enabled.
-- ROLLOUT: the new packs are seeded with checkout OFF. An old customer-service binary would sell them, freeze no
-- credit_granted and settle them as "no credit" (the credit would be lost), so sale is opened only by the operator
-- script scripts/activate-plan-catalog-v2.sql after the new services run. Deactivating the old plans is safe at once.
-- Idempotent: re-running restores the catalog values below but never touches checkout_enabled of an existing row.
SET LOCAL lock_timeout = '5s';

-- What the migration is about to switch off, so the down migration can restore it (first run wins).
CREATE TABLE IF NOT EXISTS plan_catalog_v2_backup (
    code VARCHAR(50) PRIMARY KEY,
    was_active BOOLEAN NOT NULL,
    was_checkout_enabled BOOLEAN NOT NULL
);
INSERT INTO plan_catalog_v2_backup (code, was_active, was_checkout_enabled)
SELECT code, is_active, checkout_enabled FROM service_plans
WHERE code NOT IN ('img10', 'img20', 'img50', 'vid1', 'vid3', 'vid5', 'live30', 'live55', 'combo-shop', 'combo-pro', 'trial', 'free')
  AND (is_active OR checkout_enabled)
ON CONFLICT (code) DO NOTHING;

INSERT INTO service_plans
    (code, name, description, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit,
     billing_period_count, features, is_active, is_featured, checkout_enabled, sort_order, product_kind,
     live_credit_minutes, credit_granted, credit_validity_seconds, cta_label, value_note, benefit_groups, entitlements, eligibility_rank)
SELECT v.code, v.name, v.description, v.amount_vnd, v.amount_vnd, 0, 'day', v.days, '[]'::jsonb, TRUE, FALSE,
       FALSE, v.sort_order, 'plan',
       NULLIF(v.minutes, 0), v.credit, v.days * 86400, 'Mua gói', v.value_note, '[]'::jsonb,
       COALESCE((SELECT entitlements FROM service_plans WHERE code = CASE WHEN v.code = 'trial' THEN 'free' ELSE 'month' END), '{}'::jsonb),
       -- same avatar tier as the plan whose entitlements they copy: paid packs = month, trial = free
       (SELECT COALESCE(eligibility_rank, sort_order) FROM service_plans WHERE code = CASE WHEN v.code = 'trial' THEN 'free' ELSE 'month' END)
FROM (VALUES
    ('img10',      'Ảnh 10',        'Gói tạo ảnh AI, dùng trong 30 ngày.',                          50000, 0,   50, 30,  10, 'Đổi được ảnh hoặc video'),
    ('img20',      'Ảnh 20',        'Gói tạo ảnh AI, đã gồm ảnh tặng, dùng trong 30 ngày.',        100000, 0,  110, 30,  20, 'Đã gồm ảnh tặng'),
    ('img50',      'Ảnh 50',        'Gói tạo ảnh AI, đã gồm ảnh tặng, dùng trong 30 ngày.',        250000, 0,  275, 30,  30, 'Đã gồm ảnh tặng'),
    ('vid1',       'Video 1',       'Gói tạo video AI, dùng trong 30 ngày.',                        49000, 0,   49, 30,  40, 'Đổi được ảnh hoặc video'),
    ('vid3',       'Video 3',       'Gói tạo video AI, đã gồm 5 ảnh tặng, dùng trong 30 ngày.',    147000, 0,  172, 30,  50, 'Đã gồm 5 ảnh tặng'),
    ('vid5',       'Video 5',       'Gói tạo video AI, đã gồm 1 video tặng, dùng trong 30 ngày.',  245000, 0,  294, 30,  60, 'Đã gồm 1 video tặng'),
    ('live30',     'Live Basic',    '30 phút AI live kèm credit tạo ảnh, video, dùng trong 30 ngày.',  249000, 30,  50, 30,  70, '30 phút live'),
    ('live55',     'Live Standard', '55 phút AI live kèm credit tạo ảnh, video, dùng trong 30 ngày.',  419000, 55, 100, 30,  80, '55 phút live'),
    ('combo-shop', 'Combo Shop',    '55 phút AI live, 20 ảnh và 2 video, dùng trong 30 ngày.',     499000, 55, 198, 30,  90, 'Đã gộp sẵn ảnh và video'),
    ('combo-pro',  'Combo Pro',     '110 phút AI live, 45 ảnh và 4 video, dùng trong 30 ngày.',    999000, 110, 421, 30, 100, 'Đã gộp sẵn ảnh và video'),
    ('trial',      'Dùng thử',      '10 phút AI live dùng thử trong 7 ngày, do quản trị viên cấp.',     0, 10,   0,  7, 110, 'Dùng thử')
) AS v(code, name, description, amount_vnd, minutes, credit, days, sort_order, value_note)
ON CONFLICT (code) DO UPDATE SET
    name = EXCLUDED.name, description = EXCLUDED.description, amount_vnd = EXCLUDED.amount_vnd,
    original_amount_vnd = EXCLUDED.original_amount_vnd, billing_period_unit = EXCLUDED.billing_period_unit,
    billing_period_count = EXCLUDED.billing_period_count, billing_period_months = EXCLUDED.billing_period_months,
    is_active = TRUE, sort_order = EXCLUDED.sort_order, eligibility_rank = EXCLUDED.eligibility_rank,
    product_kind = 'plan', live_credit_minutes = EXCLUDED.live_credit_minutes, credit_granted = EXCLUDED.credit_granted,
    credit_validity_seconds = EXCLUDED.credit_validity_seconds, value_note = EXCLUDED.value_note,
    updated_at = CURRENT_TIMESTAMP;

UPDATE service_plans
SET is_active = FALSE, checkout_enabled = FALSE, updated_at = CURRENT_TIMESTAMP
WHERE code NOT IN ('img10', 'img20', 'img50', 'vid1', 'vid3', 'vid5', 'live30', 'live55', 'combo-shop', 'combo-pro', 'trial', 'free')
  AND (is_active OR checkout_enabled);
