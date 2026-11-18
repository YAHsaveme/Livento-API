-- "Who closed" rows show the words the viewer wrote ("chốt A01 1") next to name and time, so the shop owner can match a
-- row to the comment without opening Facebook. Owner decision 2026-11-18. Additive only: one nullable column on
-- order_intent_closers (000118). Rows written before this migration keep NULL and show no text.
--
-- The text is identity-adjacent personal data, so it lives and dies with the row: same RLS policies, same 90-day
-- expires_at purge, same erase-on-request. The application caps it at 500 characters; the column enforces the same cap.
-- Re-runnable: IF NOT EXISTS makes a second apply a no-op.
SET LOCAL lock_timeout = '5s';

ALTER TABLE order_intent_closers ADD COLUMN IF NOT EXISTS comment_text VARCHAR(500);
