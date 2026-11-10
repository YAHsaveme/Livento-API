-- Restores the 1..36 cap. NOT VALID: rows with 37..365 (day plans created after the up migration) are left alone instead of
-- failing the rollback; new and updated rows are still checked. Idempotent.
SET LOCAL lock_timeout = '5s';
ALTER TABLE service_plans DROP CONSTRAINT IF EXISTS service_plans_billing_period_check;
ALTER TABLE service_plans
    ADD CONSTRAINT service_plans_billing_period_check
        CHECK (
            billing_period_unit IN ('trial', 'day', 'month')
            AND billing_period_count BETWEEN 1 AND 36
        ) NOT VALID;
