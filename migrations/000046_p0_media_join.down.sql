DROP FUNCTION IF EXISTS p0_media_work_v1(integer);
DROP POLICY IF EXISTS stream_sessions_p0_media_scanner_select ON stream_sessions;
DROP VIEW IF EXISTS p0_media_evidence_v1;
DROP TABLE IF EXISTS p0_media_health_intervals;
DROP FUNCTION IF EXISTS p0_media_health_intervals_close_only();
DROP TABLE IF EXISTS p0_media_sessions;
DROP FUNCTION IF EXISTS p0_media_sessions_evidence_once();
REVOKE SELECT (id, tenant_id, platform, status, catalog_preparation_mode) ON stream_sessions FROM p0_media_scanner;
-- The cluster-wide role p0_media_scanner is intentionally kept (may be shared by other databases).
