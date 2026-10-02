-- Reverting the status set alone cannot succeed once a non_deliverable row
-- exists, so drop those audited rows first and let the claim write path report
-- the removed terminal state instead of silently resurrecting the identity.

DELETE FROM ai_requests WHERE status = 'non_deliverable';

ALTER TABLE ai_requests
    DROP CONSTRAINT ai_requests_status_check;

ALTER TABLE ai_requests
    ADD CONSTRAINT ai_requests_status_check CHECK (
        status IN ('processing', 'completed', 'failed', 'skipped')
    );
