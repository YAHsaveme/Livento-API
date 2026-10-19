-- Top-up packs: credit minutes sold on their own, without a subscription period.
--
-- A top-up is a service_plans row with product_kind = 'topup'. It goes through the same checkout, the same payment
-- settlement and the same credit grant (live_credit_minutes is frozen on the order at checkout), but settling it must
-- NOT touch customer_subscriptions: buying minutes never changes or extends the tenant's plan. Additive only: one column
-- with a default (every existing row stays a 'plan'), two checks, and four seed rows.

ALTER TABLE service_plans
    ADD COLUMN product_kind VARCHAR(16) NOT NULL DEFAULT 'plan';

ALTER TABLE service_plans
    ADD CONSTRAINT service_plans_product_kind_check CHECK (product_kind IN ('plan', 'topup')),
    -- a top-up that delivers no credit is meaningless: refuse it at the write
    ADD CONSTRAINT service_plans_topup_credit_check CHECK (product_kind <> 'topup' OR COALESCE(live_credit_minutes, 0) > 0);

-- The kind is FROZEN on the order at checkout, like the credit: settlement decides "does this touch the subscription" from the
-- order, never from the live catalog row, so editing a pack or a plan between checkout and payment cannot change what an
-- order that was already created does. Every existing order is a 'plan' order.
ALTER TABLE payment_orders
    ADD COLUMN product_kind VARCHAR(16) NOT NULL DEFAULT 'plan';
ALTER TABLE payment_orders
    ADD CONSTRAINT payment_orders_product_kind_check CHECK (product_kind IN ('plan', 'topup'));

-- Prices decided 2026-10-19 (see 023-prep/PRICING_DECISION_2026-10-18.md): a little above the bundled plans per minute so
-- that buying a plan stays the better deal. billing_period_* are required by older checks and are not used for top-ups.
INSERT INTO service_plans
    (code, name, description, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit,
     billing_period_count, features, is_active, is_featured, checkout_enabled, sort_order, product_kind,
     live_credit_minutes, cta_label, value_note, entitlements, benefit_groups)
VALUES
    ('topup_30',  'Nạp 30 phút',  'Thêm 30 phút live vào tài khoản. Credit không hết hạn.',  540000,  540000, 0, 'day', 1, '[]'::jsonb, TRUE, FALSE, TRUE, 210, 'topup',  30, 'Nạp thêm', '18.000 đ mỗi phút',  '{}'::jsonb, '[]'::jsonb),
    ('topup_60',  'Nạp 60 phút',  'Thêm 60 phút live vào tài khoản. Credit không hết hạn.',  990000,  990000, 0, 'day', 1, '[]'::jsonb, TRUE, FALSE, TRUE, 220, 'topup',  60, 'Nạp thêm', '16.500 đ mỗi phút',  '{}'::jsonb, '[]'::jsonb),
    ('topup_150', 'Nạp 150 phút', 'Thêm 150 phút live vào tài khoản. Credit không hết hạn.', 2250000, 2250000, 0, 'day', 1, '[]'::jsonb, TRUE, FALSE, TRUE, 230, 'topup', 150, 'Nạp thêm', '15.000 đ mỗi phút',  '{}'::jsonb, '[]'::jsonb),
    ('topup_300', 'Nạp 300 phút', 'Thêm 300 phút live vào tài khoản. Credit không hết hạn.', 4200000, 4200000, 0, 'day', 1, '[]'::jsonb, TRUE, FALSE, TRUE, 240, 'topup', 300, 'Nạp thêm', '14.000 đ mỗi phút',  '{}'::jsonb, '[]'::jsonb)
ON CONFLICT (code) DO NOTHING;
