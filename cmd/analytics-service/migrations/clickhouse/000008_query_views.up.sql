CREATE VIEW IF NOT EXISTS stream_sessions_latest AS
SELECT
    tenant_id,
    session_id,
    argMax(platform, tuple(occurred_at, ingestion_version)) AS platform,
    argMax(status, tuple(occurred_at, ingestion_version)) AS status,
    minIf(occurred_at, event_type = 'stream.session.started') AS started_at,
    maxIf(occurred_at, event_type IN ('stream.session.ended', 'stream.session.canceled', 'stream.session.failed', 'stream.session.emergency_stopped')) AS ended_at
FROM stream_events FINAL
GROUP BY tenant_id, session_id
