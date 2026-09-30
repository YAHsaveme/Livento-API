DROP POLICY IF EXISTS stream_sessions_p0_media_scan ON stream_sessions;
DROP VIEW IF EXISTS p0_media_evidence_v1;
DROP TABLE IF EXISTS p0_media_health_intervals;
DROP FUNCTION IF EXISTS p0_media_health_intervals_close_only();
DROP TABLE IF EXISTS p0_media_sessions;
DROP FUNCTION IF EXISTS p0_media_sessions_evidence_once();
