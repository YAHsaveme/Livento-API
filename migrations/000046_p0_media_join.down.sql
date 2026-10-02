DROP FUNCTION IF EXISTS p0_egress_due_v1(integer);
DROP TABLE IF EXISTS session_egress_ledger;
DROP FUNCTION IF EXISTS p0_media_work_v1(integer);
DROP POLICY IF EXISTS stream_sessions_p0_media_scanner_select ON stream_sessions;
-- Setting-gated policy of an earlier draft of this migration (unsafe: any role could open it).
DROP POLICY IF EXISTS stream_sessions_p0_media_scan ON stream_sessions;
DROP VIEW IF EXISTS p0_media_evidence_v1;
DROP TABLE IF EXISTS p0_media_health_intervals;
DROP FUNCTION IF EXISTS p0_media_health_intervals_close_only();
DROP TABLE IF EXISTS p0_media_sessions;
DROP FUNCTION IF EXISTS p0_media_sessions_evidence_once();
-- Drop the per-database scanner role. A migrator without the right to drop it keeps it (NOTICE);
-- its privileges are revoked either way, and the up migration reuses a leftover role.
DO $mig$
DECLARE
    scanner text := format('p0_media_scanner_%s',
        left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16));
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = scanner) THEN
        BEGIN
            EXECUTE format('REVOKE SELECT (id, tenant_id, platform, status, catalog_preparation_mode, created_at, updated_at) ON public.stream_sessions FROM %I', scanner);
            EXECUTE format('DROP ROLE %I', scanner);
        EXCEPTION WHEN OTHERS THEN
            RAISE NOTICE 'role % kept: %', scanner, SQLERRM;
        END;
    END IF;
END $mig$;
