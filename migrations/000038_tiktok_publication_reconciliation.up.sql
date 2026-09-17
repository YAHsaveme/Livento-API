ALTER TABLE tiktok_publications
 ADD COLUMN status_check_attempt INTEGER NOT NULL DEFAULT 0 CHECK(status_check_attempt>=0),
 ADD COLUMN status_check_after TIMESTAMPTZ NOT NULL DEFAULT (CURRENT_TIMESTAMP + INTERVAL '30 seconds');
CREATE INDEX tiktok_publications_status_due ON tiktok_publications(status_check_after,id)
 WHERE publish_id IS NOT NULL AND status <> 'FAILED';
-- Shared across workspaces/replicas and token rotations for the same app account.
-- Contains no credentials. Expired rows may be pruned without resetting an active quota window.
CREATE TABLE tiktok_status_read_limits (
 external_account_id TEXT PRIMARY KEY CHECK(length(external_account_id)>0),
 next_allowed_at TIMESTAMPTZ NOT NULL
);
