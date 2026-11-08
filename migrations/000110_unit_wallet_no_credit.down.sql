-- Rollback of 000110: back to the (never released) credit schema of 000100-000109. Like the 000100/000109 rollbacks it must run as
-- a superuser or BYPASSRLS role (the wallet tables are FORCE ROW LEVEL SECURITY) and it REFUSES while anything exists that cannot be
-- expressed as credit: unit wallet rows, units frozen on an order, a unit clawback, a unit admin command, or a plan outside the
-- catalog that grants units. An unused install rolls back cleanly. The catalog plans get their old credit amounts back.
SET LOCAL lock_timeout = '5s';

DO $guard$
DECLARE bad boolean;
BEGIN
    IF to_regclass('public.unit_wallet_lots') IS NOT NULL THEN
        IF NOT (SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user) THEN
            RAISE EXCEPTION 'run the unit wallet rollback as a superuser or BYPASSRLS role (FORCE RLS would hide wallet rows from the guard)';
        END IF;
        EXECUTE 'LOCK TABLE public.unit_wallet_lots, public.unit_wallet_ledger, public.unit_wallet_fences IN ACCESS EXCLUSIVE MODE';
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM unit_wallet_lots) OR EXISTS (SELECT 1 FROM unit_wallet_ledger) OR EXISTS (SELECT 1 FROM unit_wallet_fences)' INTO bad;
        IF bad THEN RAISE EXCEPTION 'the unit wallet has balances, ledger rows or fences; refusing to drop them. Export and clear them deliberately first'; END IF;
        EXECUTE $q$SELECT EXISTS (SELECT 1 FROM clawback_receipts WHERE wallet IN ('photo', 'video'))$q$ INTO bad;
        IF bad THEN RAISE EXCEPTION 'unit clawback receipts exist; refusing to drop that evidence'; END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'payment_orders' AND column_name = 'photo_units_granted') THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM payment_orders WHERE photo_units_granted > 0 OR video_units_granted > 0)' INTO bad;
        IF bad THEN RAISE EXCEPTION 'payment orders carry a frozen units obligation; refusing to drop it'; END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'payment_order_refunds' AND column_name = 'photo_units_granted') THEN
        EXECUTE 'SELECT EXISTS (SELECT 1 FROM payment_order_refunds WHERE photo_units_granted > 0 OR video_units_granted > 0)' INTO bad;
        IF bad THEN RAISE EXCEPTION 'order refunds clawed back units; refusing to drop that evidence'; END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'platform_admin_credit_commands' AND column_name = 'amount_units') THEN
        EXECUTE $q$SELECT EXISTS (SELECT 1 FROM platform_admin_credit_commands WHERE wallet IN ('photo', 'video'))$q$ INTO bad;
        IF bad THEN RAISE EXCEPTION 'admin unit commands exist; refusing to drop that evidence'; END IF;
    END IF;
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'service_plans' AND column_name = 'photo_units') THEN
        EXECUTE $q$SELECT EXISTS (SELECT 1 FROM service_plans WHERE (photo_units > 0 OR video_units > 0)
            AND code NOT IN ('img10', 'img20', 'img50', 'vid1', 'vid3', 'vid5', 'live30', 'live55', 'combo-shop', 'combo-pro'))$q$ INTO bad;
        IF bad THEN RAISE EXCEPTION 'a plan outside the catalog grants units; set it to zero first'; END IF;
    END IF;
END $guard$;

-- The report views of 000111 read the unit columns and tables this rollback removes: they go first (000111 down is then a no-op for them).
DROP VIEW IF EXISTS public.platform_admin_unit_usage_v1;
DROP VIEW IF EXISTS public.platform_admin_unit_sales_v1;

-- 6. media orders (and the kind of their charge attempts)
ALTER TABLE IF EXISTS media_order_intents DROP COLUMN IF EXISTS unit_kind;
DO $media$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'media_orders' AND column_name = 'units_charged') THEN
        ALTER TABLE media_orders DROP CONSTRAINT IF EXISTS media_orders_units_charged_matches_quantity;
        ALTER TABLE media_orders RENAME COLUMN units_charged TO credit_amount;
        -- the old price: photo 5, video 49 per unit
        UPDATE media_orders SET credit_amount = quantity * CASE order_type WHEN 'photo' THEN 5 ELSE 49 END;
    END IF;
END $media$;

-- 5. refunds
CREATE OR REPLACE FUNCTION payment_order_refunds_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN RAISE EXCEPTION 'payment order refunds are never deleted'; END IF;
    IF OLD.state <> 'pending' THEN RAISE EXCEPTION 'a finished refund is immutable'; END IF;
    IF NEW.order_id <> OLD.order_id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_vnd <> OLD.amount_vnd OR NEW.reason <> OLD.reason
       OR NEW.operator <> OLD.operator OR NEW.provider_reference IS DISTINCT FROM OLD.provider_reference
       OR NEW.minutes_granted_ms <> OLD.minutes_granted_ms OR NEW.credit_granted <> OLD.credit_granted OR NEW.requested_at <> OLD.requested_at THEN
        RAISE EXCEPTION 'only the clawback outcome of a pending refund can change';
    END IF;
    RETURN NEW;
END; $$;
DO $refunds$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'payment_order_refunds' AND column_name = 'photo_units_granted') THEN
        ALTER TABLE payment_order_refunds DROP CONSTRAINT IF EXISTS payment_order_refunds_final_check;
        ALTER TABLE payment_order_refunds DROP COLUMN photo_units_granted, DROP COLUMN video_units_granted,
            DROP COLUMN photo_units_recovered, DROP COLUMN video_units_recovered;
        ALTER TABLE payment_order_refunds
            ADD COLUMN credit_granted BIGINT NOT NULL DEFAULT 0 CHECK (credit_granted >= 0),
            ADD COLUMN credit_recovered BIGINT CHECK (credit_recovered >= 0 AND credit_recovered <= credit_granted);
        -- completed refunds had no units (the guard above refuses otherwise): their credit recovery is zero, pending ones stay NULL
        ALTER TABLE payment_order_refunds DISABLE TRIGGER payment_order_refunds_guard;
        UPDATE payment_order_refunds SET credit_recovered = 0 WHERE state = 'refunded';
        ALTER TABLE payment_order_refunds ENABLE TRIGGER payment_order_refunds_guard;
        ALTER TABLE payment_order_refunds ADD CONSTRAINT payment_order_refunds_final_check CHECK (
            (state = 'pending' AND completed_at IS NULL AND minutes_recovered_ms IS NULL AND credit_recovered IS NULL)
            OR (state = 'refunded' AND completed_at IS NOT NULL AND minutes_recovered_ms IS NOT NULL AND credit_recovered IS NOT NULL));
    END IF;
END $refunds$;

-- 4. orders
DO $orders$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'payment_orders' AND column_name = 'photo_units_granted') THEN
        ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_credit_grant_frozen_check;
        ALTER TABLE payment_orders DROP COLUMN photo_units_granted, DROP COLUMN video_units_granted;
        ALTER TABLE payment_orders ADD COLUMN credit_granted INTEGER NOT NULL DEFAULT 0;
        ALTER TABLE payment_orders ADD CONSTRAINT payment_orders_credit_granted_check CHECK (credit_granted >= 0);
        ALTER TABLE payment_orders ADD CONSTRAINT payment_orders_credit_grant_frozen_check
            CHECK ((credit_grant_ms = 0 AND credit_granted = 0) OR (grant_key IS NOT NULL AND grant_reason IS NOT NULL));
    END IF;
END $orders$;

-- 3. plans: the catalog gets its 000101 credit amounts and wording back
DO $plans$
DECLARE plans_role text := 'platform_admin_plans_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16);
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'service_plans' AND column_name = 'photo_units') THEN
        ALTER TABLE service_plans ADD COLUMN IF NOT EXISTS credit_granted INTEGER NOT NULL DEFAULT 0;
        ALTER TABLE service_plans DROP CONSTRAINT IF EXISTS service_plans_credit_granted_check;
        ALTER TABLE service_plans ADD CONSTRAINT service_plans_credit_granted_check CHECK (credit_granted >= 0);
        UPDATE service_plans sp SET credit_granted = v.credit, description = v.description, value_note = v.value_note
        FROM (VALUES
            ('img10',       50, 'Gói tạo ảnh AI, dùng trong 30 ngày.',                                                    'Đổi được ảnh hoặc video'),
            ('img20',      110, 'Gói tạo ảnh AI, đã gồm ảnh tặng, dùng trong 30 ngày.',                                   'Đã gồm ảnh tặng'),
            ('img50',      275, 'Gói tạo ảnh AI, đã gồm ảnh tặng, dùng trong 30 ngày.',                                   'Đã gồm ảnh tặng'),
            ('vid1',        49, 'Gói tạo video AI, dùng trong 30 ngày.',                                                  'Đổi được ảnh hoặc video'),
            ('vid3',       172, 'Gói tạo video AI, đã gồm 5 ảnh tặng, dùng trong 30 ngày.',                               'Đã gồm 5 ảnh tặng'),
            ('vid5',       294, 'Gói tạo video AI, đã gồm 1 video tặng, dùng trong 30 ngày.',                             'Đã gồm 1 video tặng'),
            ('live30',      50, '30 phút AI live kèm credit tạo ảnh, video, dùng trong 30 ngày.',                         '30 phút live'),
            ('live55',     100, '55 phút AI live kèm credit tạo ảnh, video, dùng trong 30 ngày.',                         '55 phút live'),
            ('combo-shop', 198, '55 phút AI live, 20 ảnh và 2 video, dùng trong 30 ngày.',                                'Đã gộp sẵn ảnh và video'),
            ('combo-pro',  421, '110 phút AI live, 45 ảnh và 4 video, dùng trong 30 ngày.',                               'Đã gộp sẵn ảnh và video')
        ) AS v(code, credit, description, value_note) WHERE sp.code = v.code;
        ALTER TABLE service_plans DROP COLUMN photo_units, DROP COLUMN video_units;
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = plans_role) THEN
            EXECUTE format('GRANT INSERT (code, name, description, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit, billing_period_count, is_active, is_featured, checkout_enabled, sort_order, product_kind, live_credit_minutes, credit_granted, credit_validity_seconds, badge, value_note, cta_label, benefit_groups, entitlements, eligibility_rank) ON service_plans TO %I', plans_role);
            EXECUTE format('GRANT UPDATE (name, description, amount_vnd, original_amount_vnd, billing_period_months, billing_period_unit, billing_period_count, is_active, is_featured, checkout_enabled, sort_order, live_credit_minutes, credit_granted, credit_validity_seconds, badge, value_note, cta_label, benefit_groups, eligibility_rank) ON service_plans TO %I', plans_role);
        END IF;
    END IF;
END $plans$;

-- 2. admin commands and receipts
DO $commands$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'platform_admin_credit_commands' AND column_name = 'amount_units') THEN
        ALTER TABLE platform_admin_credit_commands
            DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_wallet_check,
            DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_amount_shape_check,
            DROP CONSTRAINT IF EXISTS platform_admin_credit_commands_trial_check;
        ALTER TABLE platform_admin_credit_commands RENAME COLUMN amount_units TO amount_credit;
        ALTER TABLE platform_admin_credit_commands
            ADD CONSTRAINT platform_admin_credit_commands_wallet_check CHECK (wallet IN ('minutes', 'credit')),
            ADD CONSTRAINT platform_admin_credit_commands_amount_shape_check CHECK (
                (wallet = 'minutes' AND action IN ('grant', 'deduct') AND amount_ms > 0 AND amount_credit IS NULL)
                OR (wallet = 'credit' AND amount_ms = 0 AND amount_credit > 0 AND amount_credit <= 1000000000)),
            ADD CONSTRAINT platform_admin_credit_commands_trial_check CHECK (NOT trial OR (wallet = 'minutes' AND action = 'grant'));
    END IF;
END $commands$;
CREATE OR REPLACE FUNCTION platform_admin_credit_commands_guard() RETURNS trigger
 LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.id <> OLD.id OR NEW.tenant_id <> OLD.tenant_id OR NEW.amount_ms <> OLD.amount_ms OR NEW.reason <> OLD.reason
    OR NEW.grant_key <> OLD.grant_key OR NEW.created_by <> OLD.created_by OR NEW.created_at <> OLD.created_at
    OR NEW.wallet <> OLD.wallet OR NEW.action <> OLD.action OR NEW.trial <> OLD.trial
    OR NEW.duplicate_trial_confirmed <> OLD.duplicate_trial_confirmed
    OR NEW.amount_credit IS DISTINCT FROM OLD.amount_credit OR NEW.consume_key IS DISTINCT FROM OLD.consume_key
    OR NEW.ref IS DISTINCT FROM OLD.ref THEN
  RAISE EXCEPTION 'the payload of a credit command is immutable';
 END IF;
 IF OLD.reconcile_requested_at IS NOT NULL AND NEW.reconcile_requested_at IS DISTINCT FROM OLD.reconcile_requested_at THEN
  RAISE EXCEPTION 'the reconcile fence of a credit command cannot change once set';
 END IF;
 IF NEW.status <> OLD.status AND NOT (
    (OLD.status = 'draft' AND NEW.status = 'dispatching')
    OR (OLD.status = 'dispatching' AND NEW.status IN ('granted','replayed','pending_reconciliation'))
    OR (OLD.status = 'dispatching' AND NEW.status = 'rejected' AND OLD.reconcile_requested_at IS NULL)
    OR (OLD.status = 'pending_reconciliation' AND NEW.status IN ('granted','replayed'))) THEN
  RAISE EXCEPTION 'credit command transition % -> % is not allowed', OLD.status, NEW.status;
 END IF;
 RETURN NEW;
END; $$;
ALTER TABLE clawback_receipts DROP CONSTRAINT IF EXISTS clawback_receipts_wallet_check;
ALTER TABLE clawback_receipts ADD CONSTRAINT clawback_receipts_wallet_check CHECK (wallet IN ('minutes', 'credit'));

-- 1. the wallet: unit_wallet_* back to credit_wallet_*, without unit_kind
DO $wallet$
DECLARE c record;
BEGIN
    IF to_regclass('public.unit_wallet_lots') IS NULL THEN RETURN; END IF;
    DROP INDEX unit_wallet_lots_fefo;
    ALTER TABLE unit_wallet_lots DROP CONSTRAINT unit_wallet_lots_kind_grant_key, DROP COLUMN unit_kind;
    ALTER TABLE unit_wallet_ledger DROP CONSTRAINT unit_wallet_ledger_kind_key, DROP COLUMN unit_kind;
    ALTER TABLE unit_wallet_fences DROP CONSTRAINT unit_wallet_fences_pkey, DROP COLUMN unit_kind;
    FOR c IN SELECT conrelid::regclass::text AS tbl, conname FROM pg_constraint
              WHERE conrelid IN ('unit_wallet_lots'::regclass, 'unit_wallet_ledger'::regclass, 'unit_wallet_fences'::regclass, 'unit_wallet_allocations'::regclass)
                AND contype IN ('c', 'p', 'u', 'f') AND conname LIKE 'unit\_wallet\_%' LOOP
        EXECUTE format('ALTER TABLE %s RENAME CONSTRAINT %I TO %I', c.tbl, c.conname, 'credit_wallet_' || substr(c.conname, length('unit_wallet_') + 1));
    END LOOP;
    ALTER TABLE unit_wallet_lots RENAME TO credit_wallet_lots;
    ALTER TABLE unit_wallet_ledger RENAME TO credit_wallet_ledger;
    ALTER TABLE unit_wallet_fences RENAME TO credit_wallet_fences;
    ALTER TABLE unit_wallet_allocations RENAME TO credit_wallet_allocations;
    ALTER SEQUENCE unit_wallet_ledger_id_seq RENAME TO credit_wallet_ledger_id_seq;
    ALTER TABLE credit_wallet_lots ADD CONSTRAINT credit_wallet_lots_tenant_id_grant_key_key UNIQUE (tenant_id, grant_key);
    ALTER TABLE credit_wallet_ledger ADD CONSTRAINT credit_wallet_ledger_tenant_id_idempotency_key_key UNIQUE (tenant_id, idempotency_key);
    ALTER TABLE credit_wallet_fences ADD CONSTRAINT credit_wallet_fences_pkey PRIMARY KEY (tenant_id, consume_key);
    CREATE INDEX credit_wallet_lots_fefo ON credit_wallet_lots (tenant_id, expires_at, available_at);

    CREATE OR REPLACE FUNCTION credit_wallet_ledger_append_only() RETURNS trigger LANGUAGE plpgsql AS $f$
    BEGIN RAISE EXCEPTION 'credit wallet ledger is append-only'; END; $f$;
    DROP TRIGGER unit_wallet_ledger_no_edit ON credit_wallet_ledger;
    CREATE TRIGGER credit_wallet_ledger_no_edit BEFORE UPDATE OR DELETE ON credit_wallet_ledger
        FOR EACH ROW EXECUTE FUNCTION credit_wallet_ledger_append_only();
    DROP FUNCTION unit_wallet_ledger_append_only();
END $wallet$;
