-- A bounded delivery-retry exhaustion records the explicit non_deliverable
-- terminal state so an exhausted identity is not retried like a transient
-- transport failure. 000011 allowed only processing/completed/failed/skipped,
-- so that audited outcome was rejected by the status check and the identity
-- stayed stuck on its last in-progress claim.

ALTER TABLE ai_requests
    DROP CONSTRAINT ai_requests_status_check;

ALTER TABLE ai_requests
    ADD CONSTRAINT ai_requests_status_check CHECK (
        status IN ('processing', 'completed', 'failed', 'skipped', 'non_deliverable')
    );

COMMENT ON CONSTRAINT ai_requests_status_check ON ai_requests IS
    'non_deliverable marks a bounded retry exhaustion, distinct from failed so it is not retried as a transient transport failure.';
