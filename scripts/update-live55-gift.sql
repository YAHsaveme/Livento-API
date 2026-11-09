-- One-off for a database that already ran migration 000110 before the Live Standard gift changed (2026-11-09: 20 photo units -> 10 photo units + 1 video unit).
-- A fresh database gets the same numbers from migration 000110 itself. Safe to repeat; run scripts/activate-plan-catalog-v2.sql afterwards only if checkout was closed.
BEGIN;
UPDATE service_plans
SET photo_units = 10, video_units = 1,
    description = '55 phút AI live kèm 10 lượt tạo ảnh và 1 lượt tạo video, dùng trong 30 ngày.',
    value_note = '55 phút live, 10 lượt tạo ảnh, 1 lượt tạo video',
    updated_at = CURRENT_TIMESTAMP
WHERE code = 'live55' AND amount_vnd = 419000 AND product_kind = 'plan';
DO $$ BEGIN
  IF (SELECT count(*) FROM service_plans WHERE code = 'live55' AND photo_units = 10 AND video_units = 1 AND live_credit_minutes = 55 AND amount_vnd = 419000) <> 1 THEN
    RAISE EXCEPTION 'live55 did not end at 55 minutes / 10 photo / 1 video / 419000';
  END IF;
END $$;
COMMIT;
