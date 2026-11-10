-- Day plans may be valid for up to 365 days (admin plan API, validity_days); the 000024 check capped billing_period_count at 36.
-- Same check as before (unit list unchanged), only the upper bound moves. Idempotent.
SET LOCAL lock_timeout = '5s';
ALTER TABLE service_plans DROP CONSTRAINT IF EXISTS service_plans_billing_period_check;
ALTER TABLE service_plans
    ADD CONSTRAINT service_plans_billing_period_check
        CHECK (
            billing_period_unit IN ('trial', 'day', 'month')
            AND billing_period_count BETWEEN 1 AND 365
        );
