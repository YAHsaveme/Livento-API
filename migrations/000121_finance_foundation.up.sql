-- OC3 finance foundation: verified money movements, manual bank-statement reconciliation (maker-checker), review queue,
-- evidence documents, tenant reporting classification and immutable receipts. Decisions: ADR-001..ADR-010
-- (_OC3_20261202/ADR/OC3_FINANCE_ADRS.md). Additive and idempotent: the A2 round trip replays this file after its down,
-- which keeps every money fact (repository convention), so every statement must tolerate existing objects.
SET LOCAL lock_timeout = '5s';

-- 1. Orders reconciled from a bank statement (transfers that did not go through a PayOS link) use provider bank_transfer.
ALTER TABLE payment_orders DROP CONSTRAINT IF EXISTS payment_orders_provider_check;
ALTER TABLE payment_orders ADD CONSTRAINT payment_orders_provider_check CHECK (provider IN ('momo', 'payos', 'bank_transfer'));

-- 2. The money trail learns the reconciliation steps (superset of 000105; never narrowed again).
ALTER TABLE payment_order_events DROP CONSTRAINT IF EXISTS payment_order_events_event_check;
ALTER TABLE payment_order_events ADD CONSTRAINT payment_order_events_event_check CHECK (event IN
    ('settled', 'credit_granted', 'credit_grant_parked', 'credit_grant_retry_requested', 'cancelled_by_operator', 'refund_requested', 'refunded',
     'bank_transfer_order_created', 'claim_proposed', 'claim_rejected', 'refund_disbursed'));

-- 3. Evidence documents (ADR-006): private originals and separate redacted copies. Never public, never altered, never
-- deleted before retention_until.
CREATE TABLE IF NOT EXISTS finance_evidence_documents (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    kind TEXT NOT NULL CHECK (kind IN ('bank_statement', 'bank_transfer_screenshot', 'provider_report', 'customer_consent',
                                       'quote_or_order_confirmation', 'other')),
    media_type TEXT NOT NULL CHECK (media_type IN ('application/pdf', 'image/png', 'image/jpeg', 'text/csv',
                                                   'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet')),
    byte_size INTEGER NOT NULL CHECK (byte_size BETWEEN 1 AND 10485760),
    content BYTEA NOT NULL,
    content_sha256 BYTEA NOT NULL CHECK (octet_length(content_sha256) = 32),
    original_filename TEXT NOT NULL CHECK (char_length(original_filename) BETWEEN 1 AND 200),
    description TEXT CHECK (description IS NULL OR char_length(description) <= 300),
    tenant_id UUID REFERENCES tenants(id) ON DELETE RESTRICT,
    redaction_of UUID REFERENCES finance_evidence_documents(id) ON DELETE RESTRICT,
    uploaded_by TEXT NOT NULL CHECK (char_length(uploaded_by) BETWEEN 1 AND 100),
    uploaded_session UUID,
    uploaded_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    retention_until DATE NOT NULL,
    CONSTRAINT finance_evidence_size_matches CHECK (octet_length(content) = byte_size),
    CONSTRAINT finance_evidence_hash_matches CHECK (content_sha256 = sha256(content)),
    CONSTRAINT finance_evidence_not_self_redaction CHECK (redaction_of IS NULL OR redaction_of <> id),
    CONSTRAINT finance_evidence_content_unique UNIQUE (content_sha256)
);

CREATE TABLE IF NOT EXISTS finance_evidence_links (
    document_id UUID NOT NULL REFERENCES finance_evidence_documents(id) ON DELETE RESTRICT,
    target_kind TEXT NOT NULL CHECK (target_kind IN ('order', 'movement', 'claim', 'tenant', 'review_item')),
    target_id UUID NOT NULL,
    linked_by TEXT NOT NULL CHECK (char_length(linked_by) BETWEEN 1 AND 100),
    linked_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (document_id, target_kind, target_id)
);
CREATE INDEX IF NOT EXISTS idx_finance_evidence_links_target ON finance_evidence_links (target_kind, target_id);

CREATE TABLE IF NOT EXISTS finance_evidence_access_events (
    id BIGSERIAL PRIMARY KEY,
    document_id UUID NOT NULL REFERENCES finance_evidence_documents(id) ON DELETE RESTRICT,
    actor TEXT NOT NULL CHECK (char_length(actor) BETWEEN 1 AND 100),
    session_id UUID,
    action TEXT NOT NULL CHECK (action IN ('uploaded', 'downloaded', 'linked')),
    at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 4. Reporting classification of tenants (ADR-009). No row = customer. History is written by trigger.
CREATE TABLE IF NOT EXISTS finance_tenant_classifications (
    tenant_id UUID PRIMARY KEY REFERENCES tenants(id) ON DELETE RESTRICT,
    classification TEXT NOT NULL CHECK (classification IN ('customer', 'internal', 'test', 'demo')),
    reason TEXT NOT NULL CHECK (char_length(reason) BETWEEN 5 AND 300),
    set_by TEXT NOT NULL CHECK (char_length(set_by) BETWEEN 1 AND 100),
    set_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    version BIGINT NOT NULL DEFAULT 1 CHECK (version > 0)
);
CREATE TABLE IF NOT EXISTS finance_tenant_classification_history (
    id BIGSERIAL PRIMARY KEY,
    tenant_id UUID NOT NULL,
    classification TEXT NOT NULL,
    reason TEXT NOT NULL,
    set_by TEXT NOT NULL,
    set_at TIMESTAMPTZ NOT NULL,
    version BIGINT NOT NULL
);

-- 5. Money movements (ADR-001): the only source of cash truth. Append-only.
CREATE TABLE IF NOT EXISTS finance_money_movements (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    kind TEXT NOT NULL CHECK (kind IN ('settlement', 'refund')),
    order_id UUID NOT NULL REFERENCES payment_orders(id) ON DELETE RESTRICT,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE RESTRICT,
    amount_vnd BIGINT NOT NULL CHECK (amount_vnd >= 1),
    currency CHAR(3) NOT NULL DEFAULT 'VND' CHECK (currency = 'VND'),
    effective_at TIMESTAMPTZ NOT NULL CHECK (isfinite(effective_at)),
    effective_at_source TEXT NOT NULL CHECK (effective_at_source IN ('provider_signed', 'bank_statement', 'recorded_at_fallback', 'legacy_settled_at')),
    effective_at_raw TEXT CHECK (effective_at_raw IS NULL OR char_length(effective_at_raw) <= 64),
    provenance TEXT NOT NULL CHECK (provenance IN ('payos_webhook', 'payos_reconcile', 'momo_ipn', 'bank_statement_reconciliation', 'legacy_backfill')),
    channel TEXT NOT NULL CHECK (channel IN ('payos', 'momo', 'bank_transfer')),
    external_reference TEXT CHECK (external_reference IS NULL OR char_length(external_reference) BETWEEN 1 AND 120),
    beneficiary_account_last4 TEXT CHECK (beneficiary_account_last4 IS NULL OR beneficiary_account_last4 ~ '^[0-9A-Za-z]{1,4}$'),
    beneficiary_match TEXT NOT NULL CHECK (beneficiary_match IN ('matched', 'mismatched', 'unknown')),
    counterparty_name TEXT CHECK (counterparty_name IS NULL OR char_length(counterparty_name) <= 200),
    counterparty_account_last4 TEXT CHECK (counterparty_account_last4 IS NULL OR counterparty_account_last4 ~ '^[0-9A-Za-z]{1,4}$'),
    counterparty_bank TEXT CHECK (counterparty_bank IS NULL OR char_length(counterparty_bank) <= 120),
    source_event_provider TEXT CHECK (source_event_provider IS NULL OR char_length(source_event_provider) <= 30),
    source_event_key TEXT CHECK (source_event_key IS NULL OR char_length(source_event_key) <= 255),
    claim_id UUID,
    recorded_by TEXT NOT NULL CHECK (char_length(recorded_by) BETWEEN 1 AND 100),
    approved_by TEXT CHECK (approved_by IS NULL OR char_length(approved_by) BETWEEN 1 AND 100),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    -- A manual movement needs its claim and two different people.
    CONSTRAINT finance_movements_manual_four_eyes CHECK (provenance <> 'bank_statement_reconciliation'
        OR (claim_id IS NOT NULL AND approved_by IS NOT NULL AND approved_by <> recorded_by)),
    -- A provider movement names the authenticated event that produced it.
    CONSTRAINT finance_movements_provider_event CHECK (provenance NOT IN ('payos_webhook', 'payos_reconcile', 'momo_ipn')
        OR (source_event_provider IS NOT NULL AND source_event_key IS NOT NULL)),
    -- Cash refunds are only recognised from bank evidence through the maker-checker workflow.
    CONSTRAINT finance_movements_refund_source CHECK (kind = 'settlement' OR provenance = 'bank_statement_reconciliation'),
    CONSTRAINT finance_movements_effective_source CHECK (
        (provenance = 'bank_statement_reconciliation' AND effective_at_source = 'bank_statement')
        OR (provenance IN ('payos_webhook', 'payos_reconcile', 'momo_ipn') AND effective_at_source IN ('provider_signed', 'recorded_at_fallback'))
        OR (provenance = 'legacy_backfill' AND effective_at_source IN ('provider_signed', 'legacy_settled_at')))
);
-- One settlement per order; one bank/provider reference per movement kind (a bank credit can settle only one order).
CREATE UNIQUE INDEX IF NOT EXISTS uq_finance_movements_settlement_order ON finance_money_movements (order_id) WHERE kind = 'settlement';
CREATE UNIQUE INDEX IF NOT EXISTS uq_finance_movements_reference ON finance_money_movements (kind, external_reference) WHERE external_reference IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_finance_movements_effective ON finance_money_movements (effective_at, kind);
CREATE INDEX IF NOT EXISTS idx_finance_movements_tenant ON finance_money_movements (tenant_id, effective_at);
CREATE INDEX IF NOT EXISTS idx_finance_movements_order ON finance_money_movements (order_id, kind);

-- 6. Manual bank-statement claims (ADR-003): proposed by one subject, approved or rejected by another.
CREATE TABLE IF NOT EXISTS finance_manual_claims (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    kind TEXT NOT NULL CHECK (kind IN ('settlement', 'refund')),
    order_id UUID NOT NULL REFERENCES payment_orders(id) ON DELETE RESTRICT,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE RESTRICT,
    amount_vnd BIGINT NOT NULL CHECK (amount_vnd >= 1),
    bank_effective_at TIMESTAMPTZ NOT NULL CHECK (isfinite(bank_effective_at)),
    bank_reference TEXT NOT NULL CHECK (char_length(bank_reference) BETWEEN 1 AND 120),
    beneficiary_account_last4 TEXT NOT NULL CHECK (beneficiary_account_last4 ~ '^[0-9A-Za-z]{1,4}$'),
    counterparty_name TEXT CHECK (counterparty_name IS NULL OR char_length(counterparty_name) <= 200),
    counterparty_account_last4 TEXT CHECK (counterparty_account_last4 IS NULL OR counterparty_account_last4 ~ '^[0-9A-Za-z]{1,4}$'),
    counterparty_bank TEXT CHECK (counterparty_bank IS NULL OR char_length(counterparty_bank) <= 120),
    evidence_document_id UUID NOT NULL REFERENCES finance_evidence_documents(id) ON DELETE RESTRICT,
    note TEXT CHECK (note IS NULL OR char_length(note) <= 500),
    state TEXT NOT NULL DEFAULT 'proposed' CHECK (state IN ('proposed', 'approved', 'rejected')),
    proposed_by TEXT NOT NULL CHECK (char_length(proposed_by) BETWEEN 1 AND 100),
    proposed_session UUID NOT NULL,
    proposed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    idempotency_key UUID NOT NULL,
    request_hash BYTEA NOT NULL CHECK (octet_length(request_hash) = 32),
    decided_by TEXT CHECK (decided_by IS NULL OR char_length(decided_by) BETWEEN 1 AND 100),
    decided_session UUID,
    decided_at TIMESTAMPTZ,
    decision_reason TEXT CHECK (decision_reason IS NULL OR char_length(decision_reason) BETWEEN 3 AND 300),
    movement_id UUID REFERENCES finance_money_movements(id) ON DELETE RESTRICT,
    CONSTRAINT finance_claims_idempotency UNIQUE (proposed_by, idempotency_key),
    CONSTRAINT finance_claims_decision CHECK (
        (state = 'proposed' AND decided_by IS NULL AND decided_session IS NULL AND decided_at IS NULL AND decision_reason IS NULL AND movement_id IS NULL)
        OR (state = 'approved' AND decided_by IS NOT NULL AND decided_by <> proposed_by AND decided_session IS NOT NULL
            AND decided_at IS NOT NULL AND movement_id IS NOT NULL)
        OR (state = 'rejected' AND decided_by IS NOT NULL AND decided_at IS NOT NULL AND decision_reason IS NOT NULL AND movement_id IS NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_finance_claims_open_settlement ON finance_manual_claims (order_id) WHERE kind = 'settlement' AND state = 'proposed';
CREATE INDEX IF NOT EXISTS idx_finance_claims_state ON finance_manual_claims (state, proposed_at);

DO $fk$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'finance_movements_claim_fk') THEN
        ALTER TABLE finance_money_movements ADD CONSTRAINT finance_movements_claim_fk
            FOREIGN KEY (claim_id) REFERENCES finance_manual_claims(id) ON DELETE RESTRICT;
    END IF;
END $fk$;

-- 7. Review queue (ADR-004): evidence of real signed movements that could not be applied is never lost.
CREATE TABLE IF NOT EXISTS finance_review_items (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    kind TEXT NOT NULL CHECK (kind IN ('amount_mismatch', 'duplicate_payment', 'unknown_order', 'beneficiary_mismatch',
                                       'paid_cancelled_order', 'effective_time_anomaly', 'legacy_reference_conflict', 'claim_conflict',
                                       'reference_conflict')),
    dedupe_key TEXT NOT NULL CHECK (char_length(dedupe_key) BETWEEN 1 AND 300),
    provider TEXT CHECK (provider IS NULL OR char_length(provider) <= 30),
    external_reference TEXT CHECK (external_reference IS NULL OR char_length(external_reference) <= 120),
    provider_order_id TEXT CHECK (provider_order_id IS NULL OR char_length(provider_order_id) <= 80),
    order_id UUID REFERENCES payment_orders(id) ON DELETE RESTRICT,
    tenant_id UUID REFERENCES tenants(id) ON DELETE RESTRICT,
    amount_vnd BIGINT CHECK (amount_vnd IS NULL OR amount_vnd >= 0),
    detail JSONB NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(detail) = 'object'),
    observed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved')),
    resolution TEXT CHECK (resolution IS NULL OR char_length(resolution) BETWEEN 3 AND 300),
    resolved_by TEXT CHECK (resolved_by IS NULL OR char_length(resolved_by) BETWEEN 1 AND 100),
    resolved_at TIMESTAMPTZ,
    CONSTRAINT finance_review_items_dedupe UNIQUE (dedupe_key),
    CONSTRAINT finance_review_items_resolution CHECK (
        (status = 'open' AND resolution IS NULL AND resolved_by IS NULL AND resolved_at IS NULL)
        OR (status = 'resolved' AND resolution IS NOT NULL AND resolved_by IS NOT NULL AND resolved_at IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS idx_finance_review_items_open ON finance_review_items (observed_at) WHERE status = 'open';

-- 8. Immutable receipts (ADR-005). Gapless numbers per series and year; the snapshot is frozen at creation, the PDF at issue.
CREATE TABLE IF NOT EXISTS finance_document_counters (
    series TEXT PRIMARY KEY CHECK (series ~ '^(RC|RF)-[0-9]{4}$'),
    last_number BIGINT NOT NULL DEFAULT 0 CHECK (last_number >= 0 AND last_number <= 999999)
);
CREATE TABLE IF NOT EXISTS payment_receipts (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    kind TEXT NOT NULL CHECK (kind IN ('payment_receipt', 'refund_notice')),
    receipt_number TEXT NOT NULL CHECK (receipt_number ~ '^LVT-(RC|RF)-[0-9]{4}-[0-9]{6}$'),
    order_id UUID NOT NULL REFERENCES payment_orders(id) ON DELETE RESTRICT,
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE RESTRICT,
    purchaser_user_id UUID REFERENCES users(id) ON DELETE RESTRICT,
    movement_id UUID NOT NULL REFERENCES finance_money_movements(id) ON DELETE RESTRICT,
    related_receipt_id UUID REFERENCES payment_receipts(id) ON DELETE RESTRICT,
    snapshot JSONB NOT NULL CHECK (jsonb_typeof(snapshot) = 'object'),
    snapshot_sha256 BYTEA NOT NULL CHECK (octet_length(snapshot_sha256) = 32),
    status TEXT NOT NULL DEFAULT 'pending_render' CHECK (status IN ('pending_render', 'issued')),
    issuer JSONB CHECK (issuer IS NULL OR jsonb_typeof(issuer) = 'object'),
    pdf BYTEA,
    pdf_sha256 BYTEA CHECK (pdf_sha256 IS NULL OR octet_length(pdf_sha256) = 32),
    renderer_version TEXT CHECK (renderer_version IS NULL OR char_length(renderer_version) BETWEEN 1 AND 60),
    issued_at TIMESTAMPTZ,
    render_attempts INTEGER NOT NULL DEFAULT 0 CHECK (render_attempts >= 0),
    render_next_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    render_locked_until TIMESTAMPTZ,
    render_last_error TEXT CHECK (render_last_error IS NULL OR char_length(render_last_error) <= 200),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT payment_receipts_number_unique UNIQUE (receipt_number),
    CONSTRAINT payment_receipts_movement_unique UNIQUE (movement_id),
    CONSTRAINT payment_receipts_snapshot_hash CHECK (snapshot_sha256 = sha256(convert_to(snapshot::text, 'UTF8'))),
    CONSTRAINT payment_receipts_refund_link CHECK ((kind = 'refund_notice') = (related_receipt_id IS NOT NULL)),
    CONSTRAINT payment_receipts_issue CHECK (
        (status = 'pending_render' AND pdf IS NULL AND pdf_sha256 IS NULL AND issued_at IS NULL AND issuer IS NULL AND renderer_version IS NULL)
        OR (status = 'issued' AND pdf IS NOT NULL AND pdf_sha256 = sha256(pdf) AND issued_at IS NOT NULL AND issuer IS NOT NULL
            AND renderer_version IS NOT NULL AND render_locked_until IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_payment_receipts_due ON payment_receipts (render_next_at) WHERE status = 'pending_render';
CREATE INDEX IF NOT EXISTS idx_payment_receipts_tenant ON payment_receipts (tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_payment_receipts_order ON payment_receipts (order_id);

CREATE TABLE IF NOT EXISTS payment_receipt_access_events (
    id BIGSERIAL PRIMARY KEY,
    receipt_id UUID NOT NULL REFERENCES payment_receipts(id) ON DELETE RESTRICT,
    tenant_id UUID NOT NULL,
    actor TEXT NOT NULL CHECK (char_length(actor) BETWEEN 1 AND 100),
    channel TEXT NOT NULL CHECK (channel IN ('customer_web', 'platform_admin')),
    at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_payment_receipt_access_receipt ON payment_receipt_access_events (receipt_id, at);

-- 9. Guards.
CREATE OR REPLACE FUNCTION finance_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME USING ERRCODE = 'check_violation';
END; $$;

DO $guards$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['finance_money_movements', 'finance_evidence_access_events', 'finance_tenant_classification_history',
                             'payment_receipt_access_events', 'finance_evidence_links']
    LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I', t || '_no_edit', t);
        EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE OR DELETE ON %I FOR EACH ROW EXECUTE FUNCTION finance_append_only()', t || '_no_edit', t);
        EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I', t || '_no_truncate', t);
        EXECUTE format('CREATE TRIGGER %I BEFORE TRUNCATE ON %I FOR EACH STATEMENT EXECUTE FUNCTION finance_append_only()', t || '_no_truncate', t);
    END LOOP;
    FOREACH t IN ARRAY ARRAY['finance_evidence_documents', 'finance_manual_claims', 'finance_review_items', 'payment_receipts',
                             'finance_tenant_classifications', 'finance_document_counters']
    LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS %I ON %I', t || '_no_truncate', t);
        EXECUTE format('CREATE TRIGGER %I BEFORE TRUNCATE ON %I FOR EACH STATEMENT EXECUTE FUNCTION finance_append_only()', t || '_no_truncate', t);
    END LOOP;
END $guards$;

-- Movements: the order must exist for the same tenant; a settlement carries the order amount; refunds need a settlement,
-- never precede it and never exceed it in total. The order row lock serializes concurrent movements of one order.
CREATE OR REPLACE FUNCTION finance_movements_insert_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    order_amount bigint;
    settled_amount bigint;
    settled_effective timestamptz;
    refunded bigint;
BEGIN
    SELECT o.amount_vnd INTO order_amount FROM payment_orders o
     WHERE o.id = NEW.order_id AND o.tenant_id = NEW.tenant_id FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'movement order % does not belong to tenant %', NEW.order_id, NEW.tenant_id USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.kind = 'settlement' THEN
        IF NEW.amount_vnd <> order_amount THEN
            RAISE EXCEPTION 'settlement amount differs from the order amount' USING ERRCODE = 'check_violation';
        END IF;
        RETURN NEW;
    END IF;
    SELECT m.amount_vnd, m.effective_at INTO settled_amount, settled_effective
      FROM finance_money_movements m WHERE m.order_id = NEW.order_id AND m.kind = 'settlement';
    IF settled_amount IS NULL THEN
        RAISE EXCEPTION 'refund movement without a settlement' USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.effective_at < settled_effective THEN
        RAISE EXCEPTION 'refund movement precedes its settlement' USING ERRCODE = 'check_violation';
    END IF;
    SELECT COALESCE(sum(m.amount_vnd), 0) INTO refunded FROM finance_money_movements m WHERE m.order_id = NEW.order_id AND m.kind = 'refund';
    IF refunded + NEW.amount_vnd > settled_amount THEN
        RAISE EXCEPTION 'cumulative refunds exceed the settlement' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END; $$;
DROP TRIGGER IF EXISTS finance_movements_insert_guard ON finance_money_movements;
CREATE TRIGGER finance_movements_insert_guard BEFORE INSERT ON finance_money_movements
    FOR EACH ROW EXECUTE FUNCTION finance_movements_insert_guard();

-- No order becomes settled without its settlement movement in the same transaction (checked at commit). Only the
-- UPDATE transition is guarded: historical fixtures that insert already-settled rows are backfilled below.
CREATE OR REPLACE FUNCTION finance_settlement_requires_movement() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM finance_money_movements m WHERE m.order_id = NEW.id AND m.kind = 'settlement') THEN
        RAISE EXCEPTION 'order % settled without a settlement movement', NEW.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END; $$;
DROP TRIGGER IF EXISTS payment_orders_settlement_movement ON payment_orders;
CREATE CONSTRAINT TRIGGER payment_orders_settlement_movement AFTER UPDATE OF settled_at ON payment_orders
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
    WHEN (OLD.settled_at IS NULL AND NEW.settled_at IS NOT NULL)
    EXECUTE FUNCTION finance_settlement_requires_movement();

-- Claims: only proposed -> approved/rejected; everything proposed is frozen.
CREATE OR REPLACE FUNCTION finance_claims_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN RAISE EXCEPTION 'finance claims are never deleted' USING ERRCODE = 'check_violation'; END IF;
    IF OLD.state <> 'proposed' THEN RAISE EXCEPTION 'a decided claim is immutable' USING ERRCODE = 'check_violation'; END IF;
    IF NEW.state = 'proposed' OR (NEW.id, NEW.kind, NEW.order_id, NEW.tenant_id, NEW.amount_vnd, NEW.bank_effective_at, NEW.bank_reference,
        NEW.beneficiary_account_last4, NEW.counterparty_name, NEW.counterparty_account_last4, NEW.counterparty_bank, NEW.evidence_document_id,
        NEW.note, NEW.proposed_by, NEW.proposed_session, NEW.proposed_at, NEW.idempotency_key, NEW.request_hash)
        IS DISTINCT FROM (OLD.id, OLD.kind, OLD.order_id, OLD.tenant_id, OLD.amount_vnd, OLD.bank_effective_at, OLD.bank_reference,
        OLD.beneficiary_account_last4, OLD.counterparty_name, OLD.counterparty_account_last4, OLD.counterparty_bank, OLD.evidence_document_id,
        OLD.note, OLD.proposed_by, OLD.proposed_session, OLD.proposed_at, OLD.idempotency_key, OLD.request_hash) THEN
        RAISE EXCEPTION 'only the decision of a proposed claim can change' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END; $$;
DROP TRIGGER IF EXISTS finance_claims_guard ON finance_manual_claims;
CREATE TRIGGER finance_claims_guard BEFORE UPDATE OR DELETE ON finance_manual_claims FOR EACH ROW EXECUTE FUNCTION finance_claims_guard();

-- Review items: only open -> resolved.
CREATE OR REPLACE FUNCTION finance_review_items_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN RAISE EXCEPTION 'finance review items are never deleted' USING ERRCODE = 'check_violation'; END IF;
    IF OLD.status <> 'open' OR NEW.status <> 'resolved'
       OR (NEW.id, NEW.kind, NEW.dedupe_key, NEW.provider, NEW.external_reference, NEW.provider_order_id, NEW.order_id, NEW.tenant_id,
           NEW.amount_vnd, NEW.detail, NEW.observed_at)
          IS DISTINCT FROM (OLD.id, OLD.kind, OLD.dedupe_key, OLD.provider, OLD.external_reference, OLD.provider_order_id, OLD.order_id,
           OLD.tenant_id, OLD.amount_vnd, OLD.detail, OLD.observed_at) THEN
        RAISE EXCEPTION 'only the resolution of an open review item can change' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END; $$;
DROP TRIGGER IF EXISTS finance_review_items_guard ON finance_review_items;
CREATE TRIGGER finance_review_items_guard BEFORE UPDATE OR DELETE ON finance_review_items FOR EACH ROW EXECUTE FUNCTION finance_review_items_guard();

-- Evidence: never edited; never deleted before its retention date.
CREATE OR REPLACE FUNCTION finance_evidence_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' THEN RAISE EXCEPTION 'finance evidence documents are immutable' USING ERRCODE = 'check_violation'; END IF;
    IF OLD.retention_until >= CURRENT_DATE THEN
        RAISE EXCEPTION 'finance evidence is retained until %', OLD.retention_until USING ERRCODE = 'check_violation';
    END IF;
    RETURN OLD;
END; $$;
DROP TRIGGER IF EXISTS finance_evidence_guard ON finance_evidence_documents;
CREATE TRIGGER finance_evidence_guard BEFORE UPDATE OR DELETE ON finance_evidence_documents FOR EACH ROW EXECUTE FUNCTION finance_evidence_guard();

-- Receipts: frozen facts never change; pending_render -> issued is the only status change; an issued receipt is final.
CREATE OR REPLACE FUNCTION payment_receipts_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN RAISE EXCEPTION 'receipts are never deleted' USING ERRCODE = 'check_violation'; END IF;
    IF OLD.status = 'issued' THEN RAISE EXCEPTION 'an issued receipt is immutable' USING ERRCODE = 'check_violation'; END IF;
    IF (NEW.id, NEW.kind, NEW.receipt_number, NEW.order_id, NEW.tenant_id, NEW.purchaser_user_id, NEW.movement_id, NEW.related_receipt_id,
        NEW.snapshot, NEW.snapshot_sha256, NEW.created_at)
       IS DISTINCT FROM (OLD.id, OLD.kind, OLD.receipt_number, OLD.order_id, OLD.tenant_id, OLD.purchaser_user_id, OLD.movement_id,
        OLD.related_receipt_id, OLD.snapshot, OLD.snapshot_sha256, OLD.created_at) THEN
        RAISE EXCEPTION 'receipt facts are frozen at creation' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END; $$;
DROP TRIGGER IF EXISTS payment_receipts_guard ON payment_receipts;
CREATE TRIGGER payment_receipts_guard BEFORE UPDATE OR DELETE ON payment_receipts FOR EACH ROW EXECUTE FUNCTION payment_receipts_guard();

-- Classification history.
CREATE OR REPLACE FUNCTION finance_tenant_classification_history_write() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO finance_tenant_classification_history (tenant_id, classification, reason, set_by, set_at, version)
    VALUES (NEW.tenant_id, NEW.classification, NEW.reason, NEW.set_by, NEW.set_at, NEW.version);
    RETURN NULL;
END; $$;
DROP TRIGGER IF EXISTS finance_tenant_classification_history_write ON finance_tenant_classifications;
CREATE TRIGGER finance_tenant_classification_history_write AFTER INSERT OR UPDATE ON finance_tenant_classifications
    FOR EACH ROW EXECUTE FUNCTION finance_tenant_classification_history_write();
CREATE OR REPLACE FUNCTION finance_tenant_classifications_no_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'tenant classifications are changed, never deleted' USING ERRCODE = 'check_violation';
END; $$;
DROP TRIGGER IF EXISTS finance_tenant_classifications_no_delete ON finance_tenant_classifications;
CREATE TRIGGER finance_tenant_classifications_no_delete BEFORE DELETE ON finance_tenant_classifications
    FOR EACH ROW EXECUTE FUNCTION finance_tenant_classifications_no_delete();

-- Counters only move forward.
CREATE OR REPLACE FUNCTION finance_document_counters_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' OR NEW.series <> OLD.series OR NEW.last_number <> OLD.last_number + 1 THEN
        RAISE EXCEPTION 'document counters only advance by one' USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END; $$;
DROP TRIGGER IF EXISTS finance_document_counters_guard ON finance_document_counters;
CREATE TRIGGER finance_document_counters_guard BEFORE UPDATE OR DELETE ON finance_document_counters
    FOR EACH ROW EXECUTE FUNCTION finance_document_counters_guard();

-- 10. Backfill (ADR-001): one legacy movement per order already settled before this migration. Effective time and reference
-- come from the stored signed PayOS webhook of that order when parseable; otherwise settled_at. Idempotent.
CREATE OR REPLACE FUNCTION pg_temp.finance_try_vn_timestamp(raw text) RETURNS timestamptz LANGUAGE plpgsql AS $$
BEGIN
    IF raw IS NULL OR raw !~ '^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}$' THEN
        RETURN NULL;
    END IF;
    RETURN (raw::timestamp) AT TIME ZONE 'Asia/Ho_Chi_Minh';
EXCEPTION WHEN others THEN
    RETURN NULL;
END; $$;

WITH settled AS (
    SELECT o.id, o.tenant_id, o.amount_vnd, o.provider, o.provider_order_id, o.settled_at,
           NULLIF(btrim(o.provider_transaction_id), '') AS ref
    FROM payment_orders o
    WHERE o.settled_at IS NOT NULL AND o.status = 'paid'
      AND NOT EXISTS (SELECT 1 FROM finance_money_movements m WHERE m.order_id = o.id AND m.kind = 'settlement')
), signed AS (
    SELECT DISTINCT ON (s.id) s.id, e.payload->'data' AS data
    FROM settled s
    JOIN payment_webhook_events e ON e.provider = s.provider AND e.provider_order_id = s.provider_order_id
    WHERE s.provider = 'payos' AND e.processed_at IS NOT NULL AND jsonb_typeof(e.payload->'data') = 'object'
      AND e.payload->'data'->>'code' = '00'
      AND (s.ref IS NULL OR e.payload->'data'->>'reference' = s.ref)
    ORDER BY s.id, e.received_at, e.id
), candidates AS (
    SELECT s.*, sg.data,
           pg_temp.finance_try_vn_timestamp(sg.data->>'transactionDateTime') AS signed_at,
           count(*) FILTER (WHERE s.ref IS NOT NULL) OVER (PARTITION BY s.ref) AS ref_uses,
           EXISTS (SELECT 1 FROM finance_money_movements m WHERE m.kind = 'settlement' AND m.external_reference = s.ref) AS ref_taken
    FROM settled s LEFT JOIN signed sg ON sg.id = s.id
)
INSERT INTO finance_money_movements (kind, order_id, tenant_id, amount_vnd, currency, effective_at, effective_at_source, effective_at_raw,
    provenance, channel, external_reference, beneficiary_account_last4, beneficiary_match, counterparty_name, counterparty_account_last4,
    counterparty_bank, recorded_by)
SELECT 'settlement', c.id, c.tenant_id, c.amount_vnd, 'VND',
       COALESCE(c.signed_at, c.settled_at),
       CASE WHEN c.signed_at IS NOT NULL THEN 'provider_signed' ELSE 'legacy_settled_at' END,
       left(c.data->>'transactionDateTime', 64),
       'legacy_backfill', c.provider,
       CASE WHEN c.ref IS NOT NULL AND c.ref_uses = 1 AND NOT c.ref_taken THEN left(c.ref, 120) END,
       NULLIF(right(regexp_replace(COALESCE(c.data->>'accountNumber', ''), '[^0-9A-Za-z]', '', 'g'), 4), ''),
       'unknown',
       NULLIF(left(btrim(c.data->>'counterAccountName'), 200), ''),
       NULLIF(right(regexp_replace(COALESCE(c.data->>'counterAccountNumber', ''), '[^0-9A-Za-z]', '', 'g'), 4), ''),
       NULLIF(left(btrim(c.data->>'counterAccountBankName'), 120), ''),
       'migration:000121'
FROM candidates c
ORDER BY c.settled_at, c.id;

-- A reference shared by several settled orders cannot be attributed: those movements were written without it; flag them.
INSERT INTO finance_review_items (kind, dedupe_key, provider, external_reference, order_id, tenant_id, amount_vnd, detail)
SELECT 'legacy_reference_conflict', 'legacy_reference_conflict:' || o.id::text, o.provider, left(o.provider_transaction_id, 120), o.id, o.tenant_id,
       o.amount_vnd, jsonb_build_object('reason', 'provider reference shared by several settled orders')
FROM payment_orders o
JOIN finance_money_movements m ON m.order_id = o.id AND m.kind = 'settlement' AND m.provenance = 'legacy_backfill' AND m.external_reference IS NULL
WHERE NULLIF(btrim(o.provider_transaction_id), '') IS NOT NULL
ON CONFLICT (dedupe_key) DO NOTHING;

-- 11. Runtime access: every non-owner role that can UPDATE payment_orders (the customer-service login) works these tables
-- (pattern of 000100/000105). Nothing is granted to PUBLIC.
DO $grants$
DECLARE r text;
BEGIN
    EXECUTE 'REVOKE ALL ON finance_evidence_documents, finance_evidence_links, finance_evidence_access_events, finance_tenant_classifications,
        finance_tenant_classification_history, finance_money_movements, finance_manual_claims, finance_review_items, finance_document_counters,
        payment_receipts, payment_receipt_access_events FROM PUBLIC';
    FOR r IN
        SELECT DISTINCT a.grantee::regrole::text
        FROM pg_class c, LATERAL aclexplode(c.relacl) a
        WHERE c.oid = 'public.payment_orders'::regclass AND a.privilege_type = 'UPDATE' AND a.grantee <> 0 AND a.grantee <> c.relowner
    LOOP
        EXECUTE format('GRANT SELECT, INSERT ON finance_money_movements, finance_evidence_links, finance_evidence_access_events,
            finance_tenant_classification_history, payment_receipt_access_events TO %s', r);
        EXECUTE format('GRANT SELECT, INSERT, UPDATE ON finance_evidence_documents, finance_tenant_classifications, finance_manual_claims,
            finance_review_items, finance_document_counters, payment_receipts TO %s', r);
        EXECUTE format('GRANT USAGE ON SEQUENCE finance_evidence_access_events_id_seq, finance_tenant_classification_history_id_seq,
            payment_receipt_access_events_id_seq TO %s', r);
    END LOOP;
END $grants$;

-- 12. Masked read views for the platform administrator reader (pattern of 000105). No payer names, no evidence bytes, no
-- receipt PDFs: those are served by the owning service behind finance grants.
DO $mig$
DECLARE
    suffix text := left(encode(sha256(convert_to(current_database(), 'UTF8')), 'hex'), 16);
    owner_role text := 'platform_admin_view_' || suffix;
    reader_role text := 'platform_admin_read_' || suffix;
    migrator text := current_user;
    v text;
    acl_role text;
BEGIN
    IF (SELECT count(*) FROM pg_roles WHERE rolname IN (owner_role, reader_role)
        AND NOT (rolcanlogin OR rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)) <> 2 THEN
        RAISE EXCEPTION 'missing or unsafe platform admin roles';
    END IF;
    EXECUTE format('GRANT %I TO %I WITH SET TRUE', owner_role, migrator);
    EXECUTE format('GRANT SELECT (id, kind, order_id, tenant_id, amount_vnd, currency, effective_at, effective_at_source, provenance, channel,
        external_reference, beneficiary_account_last4, beneficiary_match, claim_id, recorded_at) ON public.finance_money_movements TO %I', owner_role);
    EXECUTE format('GRANT SELECT (id, kind, order_id, tenant_id, amount_vnd, bank_effective_at, bank_reference, beneficiary_account_last4, state,
        proposed_by, proposed_at, decided_by, decided_at, decision_reason, movement_id) ON public.finance_manual_claims TO %I', owner_role);
    EXECUTE format('GRANT SELECT (id, kind, provider, order_id, tenant_id, amount_vnd, observed_at, status, resolution, resolved_by, resolved_at)
        ON public.finance_review_items TO %I', owner_role);
    EXECUTE format('GRANT SELECT (id, kind, receipt_number, order_id, tenant_id, movement_id, related_receipt_id, status, issued_at, created_at)
        ON public.payment_receipts TO %I', owner_role);
    EXECUTE format('GRANT SELECT (tenant_id, classification, reason, set_by, set_at, version) ON public.finance_tenant_classifications TO %I', owner_role);
    EXECUTE format('GRANT SELECT (target_kind, target_id) ON public.finance_evidence_links TO %I', owner_role);
    EXECUTE format('GRANT CREATE ON SCHEMA public TO %I', owner_role);
    EXECUTE format('SET ROLE %I', owner_role);

    CREATE OR REPLACE VIEW public.platform_admin_finance_movements_v1 (movement_id, kind, order_id, merchant_id, amount_vnd, currency, effective_at,
        effective_at_source, provenance, channel, reference_masked, beneficiary_account_last4, beneficiary_match, claim_id, recorded_at,
        has_evidence, classification) WITH (security_barrier = true) AS
    SELECT m.id, m.kind, m.order_id, m.tenant_id, m.amount_vnd, m.currency, m.effective_at, m.effective_at_source, m.provenance, m.channel,
        CASE WHEN m.external_reference IS NULL THEN NULL ELSE '****' || right(m.external_reference, 4) END,
        m.beneficiary_account_last4, m.beneficiary_match, m.claim_id, m.recorded_at,
        EXISTS (SELECT 1 FROM public.finance_evidence_links l WHERE (l.target_kind = 'movement' AND l.target_id = m.id)
                OR (l.target_kind = 'order' AND l.target_id = m.order_id) OR (l.target_kind = 'claim' AND l.target_id = m.claim_id)),
        COALESCE((SELECT c.classification FROM public.finance_tenant_classifications c WHERE c.tenant_id = m.tenant_id), 'customer')
    FROM public.finance_money_movements m;
    COMMENT ON VIEW public.platform_admin_finance_movements_v1 IS
        'Verified cash movements (ADR-001). effective_at is bank/provider time; bucket in Asia/Ho_Chi_Minh. Refunds reduce net in their own effective period. Payer identity and evidence bytes are not exposed here.';

    CREATE OR REPLACE VIEW public.platform_admin_finance_claims_v1 (claim_id, kind, order_id, merchant_id, amount_vnd, bank_effective_at,
        reference_masked, beneficiary_account_last4, state, proposed_by, proposed_at, decided_by, decided_at, decision_reason, movement_id)
        WITH (security_barrier = true) AS
    SELECT c.id, c.kind, c.order_id, c.tenant_id, c.amount_vnd, c.bank_effective_at, '****' || right(c.bank_reference, 4),
        c.beneficiary_account_last4, c.state, c.proposed_by, c.proposed_at, c.decided_by, c.decided_at, c.decision_reason, c.movement_id
    FROM public.finance_manual_claims c;

    CREATE OR REPLACE VIEW public.platform_admin_finance_review_items_v1 (review_item_id, kind, provider, order_id, merchant_id, amount_vnd,
        observed_at, status, resolution, resolved_by, resolved_at) WITH (security_barrier = true) AS
    SELECT r.id, r.kind, r.provider, r.order_id, r.tenant_id, r.amount_vnd, r.observed_at, r.status, r.resolution, r.resolved_by, r.resolved_at
    FROM public.finance_review_items r;

    CREATE OR REPLACE VIEW public.platform_admin_finance_receipts_v1 (receipt_id, kind, receipt_number, order_id, merchant_id, movement_id,
        related_receipt_id, status, issued_at, created_at) WITH (security_barrier = true) AS
    SELECT p.id, p.kind, p.receipt_number, p.order_id, p.tenant_id, p.movement_id, p.related_receipt_id, p.status, p.issued_at, p.created_at
    FROM public.payment_receipts p;

    CREATE OR REPLACE VIEW public.platform_admin_finance_tenant_classes_v1 (merchant_id, classification, reason, set_by, set_at, version)
        WITH (security_barrier = true) AS
    SELECT c.tenant_id, c.classification, c.reason, c.set_by, c.set_at, c.version FROM public.finance_tenant_classifications c;

    EXECUTE format('SET ROLE %I', migrator);
    FOREACH v IN ARRAY ARRAY['platform_admin_finance_movements_v1', 'platform_admin_finance_claims_v1', 'platform_admin_finance_review_items_v1',
                             'platform_admin_finance_receipts_v1', 'platform_admin_finance_tenant_classes_v1']
    LOOP
        EXECUTE format('REVOKE ALL ON public.%I FROM PUBLIC', v);
        FOR acl_role IN
            SELECT DISTINCT r.rolname FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) acl JOIN pg_roles r ON r.oid = acl.grantee
            WHERE c.oid = to_regclass('public.' || v) AND acl.grantee <> owner_role::regrole
        LOOP
            EXECUTE format('REVOKE ALL ON public.%I FROM %I', v, acl_role);
        END LOOP;
        EXECUTE format('GRANT SELECT ON public.%I TO %I', v, reader_role);
    END LOOP;
    EXECUTE format('REVOKE CREATE ON SCHEMA public FROM %I', owner_role);
    EXECUTE format('REVOKE %I FROM %I', owner_role, migrator);
END $mig$;
