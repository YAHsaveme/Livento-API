-- Rollback keeps the finance access-log labels and their 366-day windows (golang-migrate marks the version dirty before this runs,
-- so it must never refuse): removing a label would orphan audit evidence, and the extended CHECKs are additive and harmless to an
-- older binary. 000122 up is idempotent, so a down/up round trip leaves the same constraints.
SELECT 1;
