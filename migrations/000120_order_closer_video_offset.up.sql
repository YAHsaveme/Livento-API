-- "Who closed" rows show where in the Facebook video the closing comment was written (0:24), so the shop owner can
-- find it on the replay: Facebook cannot link to one live comment, but its replay lists comments by video time.
-- Owner decision 2026-11-19. Additive only: one nullable column on order_intent_closers (000118). Rows written before
-- this migration, and comments Graph sent without live_broadcast_timestamp, keep NULL and show no time.
--
-- Not personal data by itself and it lives and dies with the row (same RLS policies, 90-day expires_at purge,
-- erase-on-request). The check bounds it to 48 hours, the same bound the application applies.
-- Re-runnable: IF NOT EXISTS makes a second apply a no-op.
SET LOCAL lock_timeout = '5s';

ALTER TABLE order_intent_closers ADD COLUMN IF NOT EXISTS video_offset_seconds INTEGER
    CONSTRAINT order_intent_closers_video_offset_check CHECK (video_offset_seconds BETWEEN 0 AND 172800);
