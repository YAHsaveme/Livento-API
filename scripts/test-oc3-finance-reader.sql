-- Run as the migration operator on a disposable database at 000121.
-- Every assertion runs in a read-only transaction.
BEGIN READ ONLY;

SELECT format('platform_admin_read_%s', left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16)) AS reader \gset

DO $proof$
BEGIN
    IF NOT EXISTS (
        SELECT FROM pg_trigger
        WHERE tgrelid = 'public.payment_orders'::regclass
          AND tgname = 'payment_orders_settlement_movement'
          AND tgenabled = 'O' AND tgdeferrable AND tginitdeferred
    ) THEN
        RAISE EXCEPTION 'enabled, initially deferred settlement guard is missing';
    END IF;
END
$proof$;

SET LOCAL ROLE :"reader";

DO $proof$
DECLARE
    projection text;
    private_query text;
BEGIN
    FOREACH projection IN ARRAY ARRAY[
        'platform_admin_finance_movements_v1', 'platform_admin_finance_claims_v1',
        'platform_admin_finance_review_items_v1', 'platform_admin_finance_receipts_v1',
        'platform_admin_finance_tenant_classes_v1'
    ] LOOP
        EXECUTE format('SELECT * FROM public.%I LIMIT 1', projection);
        IF has_table_privilege(current_user, 'public.' || projection, 'INSERT,UPDATE,DELETE,TRUNCATE')
            OR has_any_column_privilege(current_user, 'public.' || projection, 'INSERT,UPDATE') THEN
            RAISE EXCEPTION 'reader can write to %', projection;
        END IF;
    END LOOP;

    FOREACH private_query IN ARRAY ARRAY[
        'SELECT external_reference, counterparty_name FROM public.finance_money_movements LIMIT 1',
        'SELECT bank_reference FROM public.finance_manual_claims LIMIT 1',
        'SELECT detail FROM public.finance_review_items LIMIT 1',
        'SELECT snapshot, pdf FROM public.payment_receipts LIMIT 1',
        'SELECT * FROM public.finance_evidence_documents LIMIT 1',
        'SELECT * FROM public.finance_evidence_links LIMIT 1',
        'SELECT * FROM public.finance_tenant_classifications LIMIT 1'
    ] LOOP
        BEGIN
            EXECUTE private_query;
            RAISE EXCEPTION 'reader unexpectedly executed %', private_query;
        EXCEPTION WHEN insufficient_privilege THEN
            NULL;
        END;
    END LOOP;

    IF has_table_privilege(current_user, 'public.finance_money_movements', 'INSERT,UPDATE,DELETE,TRUNCATE')
        OR has_any_column_privilege(current_user, 'public.finance_money_movements', 'INSERT,UPDATE') THEN
        RAISE EXCEPTION 'reader can write to finance_money_movements';
    END IF;
END
$proof$;

ROLLBACK;
\echo PASS: finance projections readable and private access denied under platform reader
