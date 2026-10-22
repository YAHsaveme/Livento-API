-- Restore exact pre-A4 checks; validation fails atomically on incompatible evidence.
SET LOCAL lock_timeout = '5s';
ALTER TABLE public.platform_admin_audit
    DROP CONSTRAINT platform_admin_audit_check,
    ADD CONSTRAINT platform_admin_audit_check
        CHECK ((window_from IS NULL AND window_to IS NULL AND page_limit IS NULL AND page_offset IS NULL)
            OR (window_to > window_from AND window_to - window_from <= interval '31 days'
                AND page_limit BETWEEN 1 AND 100 AND page_offset BETWEEN 0 AND 10000)),
    DROP CONSTRAINT platform_admin_audit_route_check,
    ADD CONSTRAINT platform_admin_audit_route_check
        CHECK (route IN ('authoring-settings', 'credit-commands', 'credit-summary', 'dashboard', 'unknown'));
