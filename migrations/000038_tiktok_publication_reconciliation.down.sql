DROP TABLE tiktok_status_read_limits;
DROP INDEX tiktok_publications_status_due;
ALTER TABLE tiktok_publications DROP COLUMN status_check_attempt, DROP COLUMN status_check_after;
