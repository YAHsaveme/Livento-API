-- Product change (2026-11-08): the word and the idea of "credit" are gone. A plan now carries three FIXED allowances: live
-- minutes (unchanged, live_credit_lots), photo units and video units ("lượt tạo ảnh" / "lượt tạo video", 1 unit = 1 lượt).
-- Photo and video units are two typed balances of ONE wallet (unit_kind) with the same lot / FEFO / expiry / fence / clawback
-- machinery that 000100-000109 introduced; they never convert into each other and there is no price per unit.
-- Migrations 000100-000109 were never applied to any environment, so this transforms their (empty) schema in place. Nothing
-- is lost when a table is empty; when credit data exists the migration REFUSES instead of inventing units:
--   * unit_kind has no default, so ALTER TABLE ... ADD COLUMN fails on any non-empty wallet table (row security cannot hide
--     rows from it) and is turned into an explicit error;
--   * plans, orders, refunds, admin commands and media orders that still carry credit are refused by name.
-- Re-runnable: every step first checks the old shape.
SET LOCAL lock_timeout = '5s';

-- 0. Refuse to convert credit that cannot be mapped to units.
DO $guard$
DECLARE bad boolean;
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'service_plans' AND column_name = 'credit_granted') THEN
        EXECUTE $q$SELECT EXISTS (SELECT 1 FROM service_plans WHERE credit_granted > 0
            AND code NOT IN ('img10', 'img20', 'img50', 'vid1', 'vid3', 'vid5', 'live30', 'live55', 'combo-shop', 'combo-pro'))$q$ INTO bad;
        IF bad THEN RAISE EXCEPTION 'a plan outside the 000101 catalog still grants credit; set its photo/video units by hand first'; END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'payment_orders' AND column_name = 'credit_granted') THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM payment_orders WHERE credit_granted > 0)' INTO bad;
        IF bad THEN RAISE EXCEPTION 'payment orders with a credit obligation exist; settle or cancel them before this migration'; END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'payment_order_refunds' AND column_name = 'credit_granted') THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM payment_order_refunds WHERE credit_granted > 0)' INTO bad;
        IF bad THEN RAISE EXCEPTION 'order refunds that clawed back credit exist; keep this database on 000109 or clear them deliberately'; END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'platform_admin_credit_commands' AND column_name = 'amount_credit') THEN
        EXECUTE $q$SELECT EXISTS (SELECT 1 FROM platform_admin_credit_commands WHERE wallet = 'credit')$q$ INTO bad;
        IF bad THEN RAISE EXCEPTION 'admin credit-wallet commands exist; keep this database on 000109 or clear them deliberately'; END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'media_orders' AND column_name = 'credit_amount') THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM media_orders)' INTO bad;
        IF bad THEN RAISE EXCEPTION 'media orders charged in credit exist; keep this database on 000109 or clear them deliberately'; END IF;
    END IF;
END $guard$;

-- 1. The wallet: credit_wallet_* becomes unit_wallet_*, typed by unit_kind.
DO $wallet$
DECLARE c record;
BEGIN
    IF to_regclass('public.credit_wallet_lots') IS NULL THEN RETURN; END IF;
    BEGIN
        ALTER TABLE credit_wallet_lots ADD COLUMN unit_kind TEXT NOT NULL CHECK (unit_kind IN ('photo', 'video'));
        ALTER TABLE credit_wallet_ledger ADD COLUMN unit_kind TEXT NOT NULL CHECK (unit_kind IN ('photo', 'video'));
        ALTER TABLE credit_wallet_fences ADD COLUMN unit_kind TEXT NOT NULL CHECK (unit_kind IN ('photo', 'video'));
    EXCEPTION WHEN not_null_violation THEN
        RAISE EXCEPTION 'the credit wallet holds rows; they cannot be converted to photo/video units. Export and clear them deliberately first';
    END;
    -- Keys are unique per (tenant, kind): one purchase uses ONE key for its photo lot and its video lot, like it already does for
    -- the minute lot and the unit lot.
    ALTER TABLE credit_wallet_lots DROP CONSTRAINT credit_wallet_lots_tenant_id_grant_key_key;
    ALTER TABLE credit_wallet_ledger DROP CONSTRAINT credit_wallet_ledger_tenant_id_idempotency_key_key;
    ALTER TABLE credit_wallet_fences DROP CONSTRAINT credit_wallet_fences_pkey;
    DROP INDEX credit_wallet_lots_fefo;
    ALTER TABLE credit_wallet_lots ADD CONSTRAINT unit_wallet_lots_kind_grant_key UNIQUE (tenant_id, unit_kind, grant_key);
    ALTER TABLE credit_wallet_ledger ADD CONSTRAINT unit_wallet_ledger_kind_key UNIQUE (tenant_id, unit_kind, idempotency_key);
    ALTER TABLE credit_wallet_fences ADD CONSTRAINT unit_wallet_fences_pkey PRIMARY KEY (tenant_id, unit_kind, consume_key);

    -- rename what is left (constraints carry their indexes along; NOT NULL entries are not renamable)
    FOR c IN SELECT conrelid::regclass::text AS tbl, conname FROM pg_constraint
              WHERE conrelid IN ('credit_wallet_lots'::regclass, 'credit_wallet_ledger'::regclass, 'credit_wallet_fences'::regclass, 'credit_wallet_allocations'::regclass)
                AND contype IN ('c', 'p', 'u', 'f') AND conname LIKE 'credit\_wallet\_%' LOOP
        EXECUTE format('ALTER TABLE %s RENAME CONSTRAINT %I TO %I', c.tbl, c.conname, 'unit_wallet_' || substr(c.conname, length('credit_wallet_') + 1));
    END LOOP;

    ALTER TABLE credit_wallet_lots RENAME TO unit_wallet_lots;
    ALTER TABLE credit_wallet_ledger RENAME TO unit_wallet_ledger;
    ALTER TABLE credit_wallet_fences RENAME TO unit_wallet_fences;
    ALTER TABLE credit_wallet_allocations RENAME TO unit_wallet_allocations;
    ALTER SEQUENCE credit_wallet_ledger_id_seq RENAME TO unit_wallet_ledger_id_seq;
    CREATE INDEX unit_wallet_lots_fefo ON unit_wallet_lots (tenant_id, unit_kind, expires_at, available_at);

    CREATE OR REPLACE FUNCTION unit_wallet_ledger_append_only() RETURNS trigger LANGUAGE plpgsql AS $f$
    BEGIN RAISE EXCEPTION 'unit wallet ledger is append-only'; END; $f$;
    DROP TRIGGER credit_wallet_ledger_no_edit ON unit_wallet_ledger;
    CREATE TRIGGER unit_wallet_ledger_no_edit BEFORE UPDATE OR DELETE ON unit_wallet_ledger
        FOR EACH ROW EXECUTE FUNCTION unit_wallet_ledger_append_only();
    DROP FUNCTION credit_wallet_ledger_append_only();
END $wallet$;

-- 2. Clawback receipts and admin commands name the wallet: minutes | photo | video.
ALTER TABLE clawback_receipts DROP CONSTRAINT IF EXISTS clawback_receipts_wallet_check;
ALTER TABLE clawback_receipts ADD CONSTRAINT clawback_receipts_wallet_check CHECK (wallet IN ('minutes', 'photo', 'video'));

DO $commands$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'platform_admin_credit_commands' AND column_name = 'amount_credit') THEN
        ALTER TABLE platform_admin_credit_commands RENAME COLUMN amount_credit TO amount_units;
    END IF;
END $commands$;
ALTER TABLE platform_admin_credit_commands
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_wallet_check,
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_amount_shape_check,
    DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_trial_check;
ALTER TABLE platform_admin_credit_commands
    ADD CONSTRAINT platform_admin_credit_commands_wallet_check CHECK (wallet IN ('minutes', 'photo', 'video')),
    ADD CONSTRAINT platform_admin_credit_commands_amount_shape_check CHECK (
        (wallet = 'minutes' AND action IN ('grant', 'deduct') AND amount_ms > 0 AND amount_units IS NULL)
        OR (wallet IN ('photo', 'video') AND amount_ms = 0 AND amount_units > 0 AND amount_units <= 1000000000)),
    ADD CONSTRAINT platform_admin_credit_commands_trial_check CHECK (NOT trial OR (wallet = 'minutes' AND action = 'grant'));
CREATE OR REPLACE FUNCTION platform_admin_credit_commands_guard() RETURNS trigger
 LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.id <> OLD.id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_ms <> OLD.amount_ms OR NEW.reason <> OLD.reason
    OR NEW.grant_key <> OLD.grant_key OR NEW.created_by <> OLD.created_by OR NEW.created_at <> OLD.created_at
    OR NEW.wallet <> OLD.wallet OR NEW.action <> OLD.action OR NEW.trial <> OLD.trial
    OR NEW.duplicate_trial_confirmed <> OLD.duplicate_trial_confirmed
    OR NEW.amount_units IS DISTINCT FROM OLD.amount_units OR NEW.consume_key IS DISTINCT FROM OLD.consume_key
    OR NEW.ref IS DISTINCT FROM OLD.ref THEN
  RAISE EXCEPTION 'the payload of a wallet command is immutable';
 END IF;
 -- the fence only ever moves from NULL to a time
 IF OLD.reconcile_requested_at IS NOT NULL AND NEW.reconcile_requested_at IS DISTINCT FROM OLD.reconcile_requested_at THEN
  RAISE EXCEPTION 'the reconcile fence of a wallet command cannot change once set';
 END IF;
 IF NEW.status <> OLD.status AND NOT (
    (OLD.status = 'draft' AND NEW.status = 'dispatching')
    OR (OLD.status = 'dispatching' AND NEW.status IN ('granted','replayed','pending_reconciliation'))
    OR (OLD.status = 'dispatching' AND NEW.status = 'rejected' AND OLD.reconcile_requested_at IS NULL)
    OR (OLD.status = 'pending_reconciliation' AND NEW.status IN ('granted','replayed'))) THEN
  RAISE EXCEPTION 'wallet command transition % -> % is not allowed', OLD.status, NEW.status;
 END IF;
 RETURN NEW;
END; $$;

-- 3. Plans carry the three allowances; the credit amount is gone. A plan's units expire with its validity like its minutes.
ALTER TABLE service_plans ADD COLUMN IF NOT EXISTS photo_units INTEGER NOT NULL DEFAULT 0;
ALTER TABLE service_plans ADD COLUMN IF NOT EXISTS video_units INTEGER NOT NULL DEFAULT 0;
ALTER TABLE service_plans DROP CONSTRAINT IF EXISTS service_plans_photo_units_check;
ALTER TABLE service_plans ADD CONSTRAINT service_plans_photo_units_check CHECK (photo_units >= 0);
ALTER TABLE service_plans DROP CONSTRAINT IF EXISTS service_plans_video_units_check;
ALTER TABLE service_plans ADD CONSTRAINT service_plans_video_units_check CHECK (video_units >= 0);

-- The 11 catalog rows get their fixed numbers and their wording without the word "credit". Checkout stays exactly as it is
-- (OFF until scripts/activate-plan-catalog-v2.sql runs). Only rows that exist are updated.
UPDATE service_plans sp SET photo_units = v.photo, video_units = v.video, description = v.description, value_note = v.value_note,
       updated_at = CURRENT_TIMESTAMP
FROM (VALUES
    ('img10',      10, 0, 'Gói tạo ảnh AI: 10 lượt tạo ảnh, dùng trong 30 ngày.',                                       '10 lượt tạo ảnh'),
    ('img20',      22, 0, 'Gói tạo ảnh AI: 22 lượt tạo ảnh (đã gồm 2 lượt tặng), dùng trong 30 ngày.',                  '22 lượt tạo ảnh'),
    ('img50',      55, 0, 'Gói tạo ảnh AI: 55 lượt tạo ảnh (đã gồm 5 lượt tặng), dùng trong 30 ngày.',                  '55 lượt tạo ảnh'),
    ('vid1',        0, 1, 'Gói tạo video AI: 1 lượt tạo video, dùng trong 30 ngày.',                                      '1 lượt tạo video'),
    ('vid3',        5, 3, 'Gói tạo video AI: 3 lượt tạo video và 5 lượt tạo ảnh tặng, dùng trong 30 ngày.',               '3 lượt tạo video, tặng 5 lượt tạo ảnh'),
    ('vid5',        0, 6, 'Gói tạo video AI: 6 lượt tạo video (đã gồm 1 lượt tặng), dùng trong 30 ngày.',                 '6 lượt tạo video'),
    ('live30',     10, 0, '30 phút AI live kèm 10 lượt tạo ảnh, dùng trong 30 ngày.',                                    '30 phút live, 10 lượt tạo ảnh'),
    ('live55',     10, 1, '55 phút AI live kèm 10 lượt tạo ảnh và 1 lượt tạo video, dùng trong 30 ngày.',                  '55 phút live, 10 lượt tạo ảnh, 1 lượt tạo video'),
    ('combo-shop', 20, 2, '55 phút AI live, 20 lượt tạo ảnh và 2 lượt tạo video, dùng trong 30 ngày.',                    '55 phút live, 20 lượt tạo ảnh, 2 lượt tạo video'),
    ('combo-pro',  45, 4, '110 phút AI live, 45 lượt tạo ảnh và 4 lượt tạo video, dùng trong 30 ngày.',                   '110 phút live, 45 lượt tạo ảnh, 4 lượt tạo video')
) AS v(code, photo, video, description, value_note)
WHERE sp.code = v.code;
-- TRIAL (10 live minutes, 7 days) grants no units.
UPDATE service_plans SET photo_units = 0, video_units = 0 WHERE code = 'trial';

ALTER TABLE service_plans DROP COLUMN IF EXISTS credit_granted;

-- Dropping the column dropped its column privileges: the plans role of 000102 gets the new column list.
DO $roles$
DECLARE plans_role text := 'platform_admin_plans_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = plans_role) THEN
        EXECUTE format('GRANT INSERT (code, name, description, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit, billing_period_count, is_active, is_featured, checkout_enabled, sort_order, product_kind, live_credit_minutes, photo_units, video_units, credit_validity_seconds, badge, value_note, cta_label, benefit_groups, entitlements, eligibility_rank) ON service_plans TO %I', plans_role);
        EXECUTE format('GRANT UPDATE (name, description, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit, billing_period_count, is_active, is_featured, checkout_enabled, sort_order, live_credit_minutes, photo_units, video_units, credit_validity_seconds, badge, value_note, cta_label, benefit_groups, eligibility_rank) ON service_plans TO %I', plans_role);
    END IF;
END $roles$;

-- 4. Orders freeze the units like they froze the credit: a catalog edit never changes a paid order.
DO $orders$
BEGIN
    ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_credit_grant_frozen_check;
    ALTER TABLE payment_orders DROP COLUMN IF EXISTS credit_granted;
    ALTER TABLE payment_orders ADD COLUMN IF NOT EXISTS photo_units_granted INTEGER NOT NULL DEFAULT 0;
    ALTER TABLE payment_orders ADD COLUMN IF NOT EXISTS video_units_granted INTEGER NOT NULL DEFAULT 0;
    ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_photo_units_granted_check;
    ALTER TABLE payment_orders ADD CONSTRAINT payment_orders_photo_units_granted_check CHECK (photo_units_granted >= 0);
    ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_video_units_granted_check;
    ALTER TABLE payment_orders ADD CONSTRAINT payment_orders_video_units_granted_check CHECK (video_units_granted >= 0);
    -- Every grant (minutes and units) shares one key, one status and one retry worker, so a units-only order needs the key too.
    ALTER TABLE payment_orders ADD CONSTRAINT payment_orders_credit_grant_frozen_check
        CHECK ((credit_grant_ms = 0 AND photo_units_granted = 0 AND video_units_granted = 0) OR (grant_key IS NOT NULL AND grant_reason IS NOT NULL));
END $orders$;

-- 5. Manual refund record: what was granted and what could be taken back, per kind.
DO $refunds$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'payment_order_refunds' AND column_name = 'credit_granted') THEN
        ALTER TABLE payment_order_refunds DROP CONSTRAINT IF EXISTS payment_order_refunds_final_check;
        ALTER TABLE payment_order_refunds DROP COLUMN credit_granted, DROP COLUMN credit_recovered;
        ALTER TABLE payment_order_refunds
            ADD COLUMN photo_units_granted BIGINT NOT NULL DEFAULT 0 CHECK (photo_units_granted >= 0),
            ADD COLUMN video_units_granted BIGINT NOT NULL DEFAULT 0 CHECK (video_units_granted >= 0),
            ADD COLUMN photo_units_recovered BIGINT CHECK (photo_units_recovered >= 0 AND photo_units_recovered <= photo_units_granted),
            ADD COLUMN video_units_recovered BIGINT CHECK (video_units_recovered >= 0 AND video_units_recovered <= video_units_granted);
        -- A refund finished before this migration granted and recovered no units: backfill zero recovery (the immutability guard is
        -- bypassed for exactly this statement) so the completed-row rule below holds; pending rows keep NULL.
        ALTER TABLE payment_order_refunds DISABLE TRIGGER payment_order_refunds_guard;
        UPDATE payment_order_refunds SET photo_units_recovered = 0, video_units_recovered = 0 WHERE state = 'refunded';
        ALTER TABLE payment_order_refunds ENABLE TRIGGER payment_order_refunds_guard;
        ALTER TABLE payment_order_refunds ADD CONSTRAINT payment_order_refunds_final_check CHECK (
            (state = 'pending' AND completed_at IS NULL AND minutes_recovered_ms IS NULL AND photo_units_recovered IS NULL AND video_units_recovered IS NULL)
            OR (state = 'refunded' AND completed_at IS NOT NULL AND minutes_recovered_ms IS NOT NULL
                AND photo_units_recovered IS NOT NULL AND video_units_recovered IS NOT NULL));
    END IF;
END $refunds$;
CREATE OR REPLACE FUNCTION payment_order_refunds_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN RAISE EXCEPTION 'payment order refunds are never deleted'; END IF;
    IF OLD.state <> 'pending' THEN RAISE EXCEPTION 'a finished refund is immutable'; END IF;
    IF NEW.order_id <> OLD.order_id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_vnd <> OLD.amount_vnd OR NEW.reason <> OLD.reason
       OR NEW.operator <> OLD.operator OR NEW.provider_reference IS DISTINCT FROM OLD.provider_reference
       OR NEW.minutes_granted_ms <> OLD.minutes_granted_ms OR NEW.photo_units_granted <> OLD.photo_units_granted
       OR NEW.video_units_granted <> OLD.video_units_granted OR NEW.requested_at <> OLD.requested_at THEN
        RAISE EXCEPTION 'only the clawback outcome of a pending refund can change';
    END IF;
    RETURN NEW;
END; $$;

-- 6. Media orders: an order of N photos (or N videos) charges N units of its own kind at submit.
DO $media$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'media_orders' AND column_name = 'credit_amount') THEN
        ALTER TABLE media_orders RENAME COLUMN credit_amount TO units_charged;
        ALTER TABLE media_orders DROP CONSTRAINT IF EXISTS media_orders_units_charged_matches_quantity;
        ALTER TABLE media_orders ADD CONSTRAINT media_orders_units_charged_matches_quantity CHECK (units_charged = quantity);
    END IF;
END $media$;

-- The attempt record also names the kind, because the sweeper compensates an attempt that never became an order and must
-- know which balance to give back to. No default: an attempt without a kind cannot exist, and a database that holds attempts
-- of the credit era is refused.
DO $intents$
BEGIN
    IF to_regclass('public.media_order_intents') IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM information_schema.columns WHERE table_name = 'media_order_intents' AND column_name = 'unit_kind') THEN
        BEGIN
            ALTER TABLE media_order_intents ADD COLUMN unit_kind TEXT NOT NULL CHECK (unit_kind IN ('photo', 'video'));
        EXCEPTION WHEN not_null_violation THEN
            RAISE EXCEPTION 'media order charge attempts of the credit era exist; keep this database on 000109 or clear them deliberately';
        END;
    END IF;
END $intents$;
