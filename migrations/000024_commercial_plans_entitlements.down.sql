DROP POLICY IF EXISTS subscription_entitlement_events_tenant_isolation
    ON subscription_entitlement_events;
DROP TABLE IF EXISTS subscription_entitlement_events;

DROP POLICY IF EXISTS subscription_entitlement_counters_tenant_isolation
    ON subscription_entitlement_counters;
DROP TABLE IF EXISTS subscription_entitlement_counters;

ALTER TABLE customer_subscriptions
    DROP CONSTRAINT IF EXISTS customer_subscriptions_catalog_version_check,
    DROP CONSTRAINT IF EXISTS customer_subscriptions_entitlements_snapshot_object_check,
    DROP CONSTRAINT IF EXISTS customer_subscriptions_plan_snapshot_object_check,
    DROP COLUMN IF EXISTS entitlements_snapshot,
    DROP COLUMN IF EXISTS plan_snapshot,
    DROP COLUMN IF EXISTS plan_catalog_version,
    DROP COLUMN IF EXISTS plan_code_snapshot;

DROP TRIGGER IF EXISTS trg_plan_entitlement_definitions_updated_at
    ON plan_entitlement_definitions;
DROP TABLE IF EXISTS plan_entitlement_definitions;

UPDATE tenant_members
SET role = 'member'
WHERE role IN ('content', 'operator', 'moderator', 'viewer');
UPDATE tenant_invitations
SET role = 'member'
WHERE role IN ('content', 'operator', 'moderator', 'viewer');

ALTER TABLE tenant_invitations
    DROP CONSTRAINT IF EXISTS tenant_invitations_role_check,
    ADD CONSTRAINT tenant_invitations_role_check CHECK (role IN ('admin', 'member'));
ALTER TABLE tenant_members
    DROP CONSTRAINT IF EXISTS tenant_members_role_check,
    ADD CONSTRAINT tenant_members_role_check CHECK (role IN ('owner', 'admin', 'member'));

UPDATE service_plans
SET billing_period_months = GREATEST(billing_period_months, 1);

ALTER TABLE service_plans
    DROP CONSTRAINT IF EXISTS service_plans_catalog_version_check,
    DROP CONSTRAINT IF EXISTS service_plans_entitlements_object_check,
    DROP CONSTRAINT IF EXISTS service_plans_benefit_groups_array_check,
    DROP CONSTRAINT IF EXISTS service_plans_billing_period_check,
    DROP CONSTRAINT IF EXISTS service_plans_monthly_equivalent_check,
    DROP CONSTRAINT IF EXISTS service_plans_original_price_check,
    DROP CONSTRAINT IF EXISTS service_plans_billing_period_months_check,
    DROP COLUMN IF EXISTS catalog_version,
    DROP COLUMN IF EXISTS entitlements,
    DROP COLUMN IF EXISTS benefit_groups,
    DROP COLUMN IF EXISTS cta_label,
    DROP COLUMN IF EXISTS value_note,
    DROP COLUMN IF EXISTS badge,
    DROP COLUMN IF EXISTS billing_period_count,
    DROP COLUMN IF EXISTS billing_period_unit,
    DROP COLUMN IF EXISTS monthly_equivalent_vnd,
    DROP COLUMN IF EXISTS original_amount_vnd,
    ADD CONSTRAINT service_plans_billing_period_months_check
        CHECK (billing_period_months BETWEEN 1 AND 36);
