-- Rollback keeps every money fact, receipt and audit route (golang-migrate marks the version dirty before this runs, so it must never
-- refuse): the refund table, receipts, revoked_at columns, extended CHECKs and the revenue view columns are additive and harmless to
-- an older binary. The audit rows view is removed by 000105's own down.
SELECT 1;
