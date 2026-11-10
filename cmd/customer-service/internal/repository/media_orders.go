package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// ErrMediaDuplicate: an order with the same (tenant, idempotency key) already exists.
var ErrMediaDuplicate = errors.New("media order already exists")

// MediaOrderNotifier queues the customer email of an order event inside the caller's transaction (same contract as the
// settlement notifier: a failure rolls the change back). dedupe must be unique per event.
type MediaOrderNotifier interface {
	MediaOrderEvent(ctx context.Context, tx pgx.Tx, tenantID, template string, payload map[string]any, dedupe string) error
}

type noopMediaNotifier struct{}

func (noopMediaNotifier) MediaOrderEvent(context.Context, pgx.Tx, string, string, map[string]any, string) error {
	return nil
}

// WithMediaNotifier installs the media-order email port.
func (r *PostgresRepository) WithMediaNotifier(n MediaOrderNotifier) *PostgresRepository {
	if n != nil {
		r.mediaNotifier = n
	}
	return r
}

const mediaOrderCols = `id::text, tenant_id::text, created_by::text, order_type, quantity, units_charged, form, status,
	idempotency_key, request_hash, consume_key, assignee::text, claimed_at, info_request, delivery_note, delivered_at,
	purge_after, files_purged_at, refund_state, refund_reason, version, created_at, updated_at`

const mediaFileCols = `id::text, tenant_id::text, order_id::text, role, object_key, file_name, content_type, size_bytes,
	status, uploaded_by, created_at, ready_at, deleted_at, delivered_at`

func scanMediaOrder(row pgx.Row) (*domain.MediaOrder, error) {
	var o domain.MediaOrder
	err := row.Scan(&o.ID, &o.TenantID, &o.CreatedBy, &o.OrderType, &o.Quantity, &o.UnitsCharged, &o.Form, &o.Status,
		&o.IdempotencyKey, &o.RequestHash, &o.ConsumeKey, &o.Assignee, &o.ClaimedAt, &o.InfoRequest, &o.DeliveryNote,
		&o.DeliveredAt, &o.PurgeAfter, &o.FilesPurgedAt, &o.RefundState, &o.RefundReason, &o.Version, &o.CreatedAt, &o.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return &o, err
}

func scanMediaFile(row pgx.Row) (*domain.MediaOrderFile, error) {
	var f domain.MediaOrderFile
	err := row.Scan(&f.ID, &f.TenantID, &f.OrderID, &f.Role, &f.ObjectKey, &f.FileName, &f.ContentType, &f.SizeBytes,
		&f.Status, &f.UploadedBy, &f.CreatedAt, &f.ReadyAt, &f.DeletedAt, &f.DeliveredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return &f, err
}

// lockMediaOrder takes the transaction-scoped advisory lock of one order (the hash of tenant + idempotency key is the order
// id). Submit, its compensation, the sweeper's intent reconciliation and the order insert all take it, so they never
// interleave on the same order.
func lockMediaOrder(ctx context.Context, tx pgx.Tx, orderID string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 108))`, orderID)
	return err
}

// mediaTx runs fn in a transaction. tenant == "" is the team scope (cross-tenant: team routes and the sweeper).
func (r *PostgresRepository) mediaTx(ctx context.Context, tenant string, fn func(pgx.Tx) error) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	scope := ""
	if tenant == "" {
		scope = "team"
	}
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_tenant',$1,true),set_config('app.media_orders_scope',$2,true)`, tenant, scope); err != nil {
		return err
	}
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresRepository) mediaEvent(ctx context.Context, tx pgx.Tx, o *domain.MediaOrder, event, kind, actor string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	raw, _ := json.Marshal(detail)
	_, err := tx.Exec(ctx, `INSERT INTO media_order_events(tenant_id,order_id,event_type,actor_kind,actor_id,detail) VALUES($1,$2,$3,$4,$5,$6)`,
		o.TenantID, o.ID, event, kind, actor, raw)
	return err
}

func (r *PostgresRepository) mediaMail(ctx context.Context, tx pgx.Tx, o *domain.MediaOrder, template string, extra map[string]any) error {
	payload := map[string]any{"order_code": domain.OrderCode(o.ID), "order_type": o.OrderType, "quantity": o.Quantity, "units_charged": o.UnitsCharged}
	for k, v := range extra {
		payload[k] = v
	}
	return r.mediaNotifier.MediaOrderEvent(ctx, tx, o.TenantID, template, payload, fmt.Sprintf("%s:%d", o.ID, o.Version))
}

// bumpMediaOrder raises the version of an order whose status did not change (results attached, fix filed or rejected), so
// clients and email dedupe keys can tell the states apart.
func bumpMediaOrder(ctx context.Context, tx pgx.Tx, o *domain.MediaOrder) error {
	return tx.QueryRow(ctx, `UPDATE media_orders SET version=version+1, updated_at=now() WHERE id=$1 RETURNING version, updated_at`, o.ID).Scan(&o.Version, &o.UpdatedAt)
}

// moveMediaOrder is the one state transition: it updates the order only if its status is one of from (and, for customer
// scope, it belongs to the tenant), so two racing callers cannot both win. extraSet adds columns with params from $5.
func (r *PostgresRepository) moveMediaOrder(ctx context.Context, tx pgx.Tx, tenant, id string, from []string, to, extraSet string, args ...any) (*domain.MediaOrder, error) {
	q := fmt.Sprintf(`UPDATE media_orders SET status=$2, version=version+1, updated_at=now()%s WHERE id=$1 AND status=ANY($3) AND ($4='' OR tenant_id::text=$4) RETURNING %s`, extraSet, mediaOrderCols)
	o, err := scanMediaOrder(tx.QueryRow(ctx, q, append([]any{id, to, from, tenant}, args...)...))
	if !errors.Is(err, domain.ErrNotFound) {
		return o, err
	}
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM media_orders WHERE id=$1 AND ($2='' OR tenant_id::text=$2)`, id, tenant).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return nil, domain.ErrStateConflict
}

func (r *PostgresRepository) CreateMediaUploadFile(ctx context.Context, f domain.MediaOrderFile) error {
	return r.mediaTx(ctx, f.TenantID, func(tx pgx.Tx) error {
		if f.OrderID != nil {
			var status string
			err := tx.QueryRow(ctx, `SELECT status FROM media_orders WHERE id=$1 AND tenant_id=$2`, *f.OrderID, f.TenantID).Scan(&status)
			if errors.Is(err, pgx.ErrNoRows) {
				return domain.ErrNotFound
			}
			if err != nil {
				return err
			}
			if status != domain.MediaStatusInProgress && status != domain.MediaStatusRedoInProgress {
				return domain.ErrStateConflict
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO media_order_files(id,tenant_id,order_id,role,object_key,file_name,content_type,size_bytes,uploaded_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			f.ID, f.TenantID, f.OrderID, f.Role, f.ObjectKey, f.FileName, f.ContentType, f.SizeBytes, f.UploadedBy)
		return err
	})
}

func (r *PostgresRepository) FindMediaOrderByKey(ctx context.Context, tenant, key string) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		o, err = scanMediaOrder(tx.QueryRow(ctx, `SELECT `+mediaOrderCols+` FROM media_orders WHERE tenant_id=$1 AND idempotency_key=$2`, tenant, key))
		return err
	})
	return o, err
}

// PendingMediaFiles loads the given uploads if they are the tenant's, of the role, and not attached yet.
// With orderID == "" the files are unattached customer inputs; otherwise pending files of that order.
func (r *PostgresRepository) PendingMediaFiles(ctx context.Context, tenant, orderID, role string, ids []string) ([]domain.MediaOrderFile, error) {
	var out []domain.MediaOrderFile
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+mediaFileCols+` FROM media_order_files WHERE tenant_id=$1 AND role=$2 AND status='pending'
			AND id::text=ANY($3) AND (($4='' AND order_id IS NULL) OR order_id::text=$4) ORDER BY created_at,id`, tenant, role, ids, orderID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			f, err := scanMediaFile(rows)
			if err != nil {
				return err
			}
			out = append(out, *f)
		}
		return rows.Err()
	})
	return out, err
}

// attachMediaFiles marks verified uploads ready, binds customer inputs to the order and swaps in the immutable copy's key.
// Every id must match exactly one still-pending row: a file the sweeper already claimed no longer matches.
func attachMediaFiles(ctx context.Context, tx pgx.Tx, o *domain.MediaOrder, role string, proofs map[string]domain.MediaFileProof) error {
	for id, p := range proofs {
		tag, err := tx.Exec(ctx, `UPDATE media_order_files SET order_id=$2, status='ready', ready_at=now(), size_bytes=$3,
			object_key=COALESCE(NULLIF($6,''), object_key), etag=NULLIF($7,'')
			WHERE id=$1 AND tenant_id=$4 AND role=$5 AND status='pending' AND (order_id IS NULL OR order_id=$2)`,
			id, o.ID, p.Size, o.TenantID, role, p.FinalKey, p.ETag)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return domain.ErrFileInvalid
		}
	}
	return nil
}

// ---- unit charge intents ----

// BeginMediaIntent records (or resumes) the charge attempt of an order before the wallet is called. A completed attempt
// means the order exists (ErrMediaDuplicate); a refunded one is closed for good, so a retry opens attempt+1 with a new
// wallet key; an open one is resumed (a twin request, or a retry after a crash). The same order id with different content
// is an idempotency conflict.
func (r *PostgresRepository) BeginMediaIntent(ctx context.Context, o *domain.MediaOrder, actor string) (attempt int, err error) {
	err = r.mediaTx(ctx, o.TenantID, func(tx pgx.Tx) error {
		if err := lockMediaOrder(ctx, tx, o.ID); err != nil {
			return err
		}
		var state, hash string
		err := tx.QueryRow(ctx, `SELECT attempt, state, request_hash FROM media_order_intents WHERE order_id=$1 ORDER BY attempt DESC LIMIT 1`, o.ID).Scan(&attempt, &state, &hash)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			attempt = 1
		case err != nil:
			return err
		case hash != o.RequestHash:
			return domain.ErrIdempotencyConflict
		case state == domain.IntentCompleted:
			return ErrMediaDuplicate
		case state == domain.IntentRefunded || state == domain.IntentRefunding:
			attempt++ // a refund was started or done: that wallet key is never reused
		default:
			return nil // open: resume
		}
		_, err = tx.Exec(ctx, `INSERT INTO media_order_intents(order_id,attempt,tenant_id,idempotency_key,request_hash,actor,amount,consume_key,unit_kind)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, o.ID, attempt, o.TenantID, o.IdempotencyKey, o.RequestHash, actor, o.UnitsCharged, domain.MediaConsumeKey(o.ID, attempt), domain.MediaUnitKind(o.OrderType))
		return err
	})
	return attempt, err
}

// SetMediaIntentState moves an OPEN intent (pending or consumed) forward; it reports false when it was already closed.
func (r *PostgresRepository) SetMediaIntentState(ctx context.Context, tenant, orderID string, attempt int, state string) (bool, error) {
	changed := false
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) error {
		if err := lockMediaOrder(ctx, tx, orderID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE media_order_intents SET state=$3, updated_at=now() WHERE order_id=$1 AND attempt=$2 AND state IN ('pending','consumed')`, orderID, attempt, state)
		changed = err == nil && tag.RowsAffected() == 1
		return err
	})
	return changed, err
}

// MediaIntentOpen reports whether the attempt can still consume and commit (the sweeper did not close it). It is the fence
// a worker checks before it touches the wallet.
func (r *PostgresRepository) MediaIntentOpen(ctx context.Context, tenant, orderID string, attempt int) (open bool, err error) {
	err = r.mediaTx(ctx, tenant, func(tx pgx.Tx) error {
		if err := lockMediaOrder(ctx, tx, orderID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM media_order_intents WHERE order_id=$1 AND attempt=$2 AND state IN ('pending','consumed'))`, orderID, attempt).Scan(&open)
	})
	return open, err
}

// AttemptFate reports, under the order lock, what became of an attempt: its state and the consumption key of the order, if one exists. A worker
// whose own attempt was closed under it asks this before returning any charge: if the attempt completed or the order exists,
// the charge belongs to a live order and must stay.
func (r *PostgresRepository) AttemptFate(ctx context.Context, tenant, orderID string, attempt int) (state string, orderConsumeKey string, err error) {
	err = r.mediaTx(ctx, tenant, func(tx pgx.Tx) error {
		if err := lockMediaOrder(ctx, tx, orderID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT state FROM media_order_intents WHERE order_id=$1 AND attempt=$2`, orderID, attempt).Scan(&state); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// orderConsumeKey is empty when no order exists; otherwise it names the consumption that paid for it.
		if err := tx.QueryRow(ctx, `SELECT consume_key FROM media_orders WHERE id=$1`, orderID).Scan(&orderConsumeKey); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	return state, orderConsumeKey, err
}

// Outcomes of SettleMediaIntent.
const (
	SettledCompleted = "completed" // the order exists: nothing is refunded
	SettledRefunded  = "refunded"  // no order: the charge was returned and the attempt closed
	SettledClosed    = "closed"    // somebody closed the attempt already: nothing to do
)

// SettleMediaIntent is the one place a charge is compensated, for the failed submit and the sweeper alike, in three steps:
//  1. under the order lock: re-read the attempt (a closed one is left alone), look the order up again (it exists -> the attempt
//     is completed, nothing is refunded), otherwise persist 'refunding' and commit. From here the attempt is non-consumable: a
//     late insert finds it closed, and a retry opens attempt+1 with a new wallet key.
//  2. call refund (idempotent by key) with no database transaction open. If it fails or its answer is lost, the intent stays
//     'refunding' and the sweeper retries it, so a consumption that was refunded remotely is never reusable.
//  3. under the lock: mark the attempt refunded.
func (r *PostgresRepository) SettleMediaIntent(ctx context.Context, i domain.MediaIntent, refund func(context.Context) error) (outcome string, err error) {
	proceed := false
	err = r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		if err := lockMediaOrder(ctx, tx, i.OrderID); err != nil {
			return err
		}
		var state string
		switch err := tx.QueryRow(ctx, `SELECT state FROM media_order_intents WHERE order_id=$1 AND attempt=$2`, i.OrderID, i.Attempt).Scan(&state); {
		case errors.Is(err, pgx.ErrNoRows):
			outcome = SettledClosed
			return nil
		case err != nil:
			return err
		}
		switch state {
		case domain.IntentCompleted, domain.IntentRefunded:
			outcome = SettledClosed
			return nil
		case domain.IntentRefunding:
			proceed = true // a previous refund did not finish: retry it
			return nil
		}
		var consumeKey string
		switch err := tx.QueryRow(ctx, `SELECT consume_key FROM media_orders WHERE id=$1`, i.OrderID).Scan(&consumeKey); {
		case err == nil && consumeKey == i.ConsumeKey:
			outcome = SettledCompleted
			_, err = tx.Exec(ctx, `UPDATE media_order_intents SET state='completed', updated_at=now() WHERE order_id=$1 AND attempt=$2`, i.OrderID, i.Attempt)
			return err
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		proceed = true
		_, err := tx.Exec(ctx, `UPDATE media_order_intents SET state='refunding', updated_at=now() WHERE order_id=$1 AND attempt=$2`, i.OrderID, i.Attempt)
		return err
	})
	if err != nil || !proceed {
		return outcome, err
	}
	if err = refund(ctx); err != nil {
		return "", err
	}
	err = r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		if err := lockMediaOrder(ctx, tx, i.OrderID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE media_order_intents SET state='refunded', updated_at=now() WHERE order_id=$1 AND attempt=$2 AND state='refunding'`, i.OrderID, i.Attempt)
		return err
	})
	if err != nil {
		return "", err
	}
	return SettledRefunded, nil
}

// ReferencedMediaKeys returns which of the keys some file row points at (a key that is referenced must never be deleted).
func (r *PostgresRepository) ReferencedMediaKeys(ctx context.Context, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT object_key FROM media_order_files WHERE object_key=ANY($1)`, keys)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			out[k] = true
		}
		return rows.Err()
	})
	return out, err
}

// StaleMediaIntents lists open attempts nobody finished for olderThan (a crash between the wallet and the order).
func (r *PostgresRepository) StaleMediaIntents(ctx context.Context, olderThan time.Duration, limit int) ([]domain.MediaIntent, error) {
	var out []domain.MediaIntent
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT order_id::text, attempt, tenant_id::text, idempotency_key, request_hash, actor, amount, consume_key, state, updated_at, unit_kind
			FROM media_order_intents WHERE state IN ('pending','consumed','refunding') AND updated_at < now() - make_interval(secs=>$1) ORDER BY updated_at LIMIT $2`, olderThan.Seconds(), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var i domain.MediaIntent
			if err := rows.Scan(&i.OrderID, &i.Attempt, &i.TenantID, &i.IdempotencyKey, &i.RequestHash, &i.Actor, &i.Amount, &i.ConsumeKey, &i.State, &i.UpdatedAt, &i.Kind); err != nil {
				return err
			}
			out = append(out, i)
		}
		return rows.Err()
	})
	return out, err
}

// InsertMediaOrder creates the order, attaches the verified files and completes the intent in ONE transaction. If the
// intent is no longer open (the sweeper refunded it) nothing is written.
func (r *PostgresRepository) InsertMediaOrder(ctx context.Context, o *domain.MediaOrder, attempt int, proofs map[string]domain.MediaFileProof) error {
	err := r.mediaTx(ctx, o.TenantID, func(tx pgx.Tx) error {
		if err := lockMediaOrder(ctx, tx, o.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO media_orders(id,tenant_id,created_by,order_type,quantity,units_charged,form,idempotency_key,request_hash,consume_key)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, o.ID, o.TenantID, o.CreatedBy, o.OrderType, o.Quantity, o.UnitsCharged, []byte(o.Form), o.IdempotencyKey, o.RequestHash, o.ConsumeKey)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE media_order_intents SET state='completed', updated_at=now() WHERE order_id=$1 AND attempt=$2 AND state IN ('pending','consumed')`, o.ID, attempt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return domain.ErrStateConflict
		}
		if err = attachMediaFiles(ctx, tx, o, domain.MediaRoleInput, proofs); err != nil {
			return err
		}
		if err = r.mediaEvent(ctx, tx, o, "created", "customer", o.CreatedBy, map[string]any{"units_charged": o.UnitsCharged, "unit_kind": domain.MediaUnitKind(o.OrderType)}); err != nil {
			return err
		}
		o.Version = 1
		if err = r.mediaMail(ctx, tx, o, "media_order_received", nil); err != nil {
			return err
		}
		r.mediaTeamMail(ctx, tx, o, "media_team_new_order")
		return nil
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return ErrMediaDuplicate
	}
	return err
}

func (r *PostgresRepository) ListMediaOrders(ctx context.Context, tenant string, f domain.MediaOrderFilter) ([]domain.MediaOrder, error) {
	order := "created_at, id"
	if f.Newest {
		order = "created_at DESC, id DESC"
	}
	if f.Statuses == nil {
		f.Statuses = []string{}
	}
	var out []domain.MediaOrder
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+mediaOrderCols+` FROM media_orders
			WHERE ($1='' OR tenant_id::text=$1) AND (cardinality($2::text[])=0 OR status=ANY($2)) AND ($3='' OR order_type=$3)
			AND ($4='' OR ($4='unassigned' AND assignee IS NULL) OR assignee::text=$4)
			ORDER BY `+order+` LIMIT $5 OFFSET $6`, f.TenantID, f.Statuses, f.OrderType, f.Assignee, f.Limit, f.Offset)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			o, err := scanMediaOrder(rows)
			if err != nil {
				return err
			}
			out = append(out, *o)
		}
		return rows.Err()
	})
	return out, err
}

// GetMediaOrder reads one order with its files, fix request and history. tenant == "" is the team scope; a customer never
// sees a result that was not delivered yet, nor any result once the order is refunded or cancelled (replacement results attached during a redo stay hidden until the next delivery).
func (r *PostgresRepository) GetMediaOrder(ctx context.Context, tenant, id string) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		if o, err = scanMediaOrder(tx.QueryRow(ctx, `SELECT `+mediaOrderCols+` FROM media_orders WHERE id=$1 AND ($2='' OR tenant_id::text=$2)`, id, tenant)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+mediaFileCols+` FROM media_order_files WHERE order_id=$1 AND status<>'pending'
			AND ($2='' OR role<>'result' OR (delivered_at IS NOT NULL AND $3 NOT IN ('refunded','cancelled'))) ORDER BY created_at,id`, id, tenant, o.Status)
		if err != nil {
			return err
		}
		for rows.Next() {
			f, err := scanMediaFile(rows)
			if err != nil {
				rows.Close()
				return err
			}
			o.Files = append(o.Files, *f)
		}
		rows.Close()
		var fx domain.MediaFixRequest
		err = tx.QueryRow(ctx, `SELECT id::text, order_id::text, reason, file_ids::text[], note, status, decision_reason, decided_at, created_at FROM media_order_fix_requests WHERE order_id=$1`, id).
			Scan(&fx.ID, &fx.OrderID, &fx.Reason, &fx.FileIDs, &fx.Note, &fx.Status, &fx.DecisionReason, &fx.DecidedAt, &fx.CreatedAt)
		if err == nil {
			o.FixRequest = &fx
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		ev, err := tx.Query(ctx, `SELECT event_type, actor_kind, actor_id, detail, created_at FROM media_order_events WHERE order_id=$1 ORDER BY id`, id)
		if err != nil {
			return err
		}
		defer ev.Close()
		for ev.Next() {
			var e domain.MediaOrderEvent
			if err := ev.Scan(&e.EventType, &e.ActorKind, &e.ActorID, &e.Detail, &e.CreatedAt); err != nil {
				return err
			}
			o.Events = append(o.Events, e)
		}
		return ev.Err()
	})
	return o, err
}

// GetMediaFile returns one file of the order (never a pending upload). For a customer (tenant set) a result is returned only
// once it was delivered.
func (r *PostgresRepository) GetMediaFile(ctx context.Context, tenant, orderID, fileID string) (*domain.MediaOrderFile, error) {
	var f *domain.MediaOrderFile
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		f, err = scanMediaFile(tx.QueryRow(ctx, `SELECT `+mediaFileCols+` FROM media_order_files WHERE id=$1 AND order_id=$2 AND status<>'pending'
			AND ($3='' OR (tenant_id::text=$3 AND (role<>'result' OR (delivered_at IS NOT NULL
				AND EXISTS (SELECT 1 FROM media_orders o WHERE o.id=order_id AND o.status NOT IN ('refunded','cancelled'))))))`, fileID, orderID, tenant))
		return err
	})
	return f, err
}

// BeginMediaRefund moves the order to cancelled/refunded and marks the unit return pending; the caller then returns the
// units and calls FinishMediaRefund. A retry after a crash finds refund_state='pending' and repeats only the return.
func (r *PostgresRepository) BeginMediaRefund(ctx context.Context, tenant, id string, from []string, to, kind, actor, reason string, purgeDays int) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		if o, err = r.moveMediaOrder(ctx, tx, tenant, id, from, to,
			`, refund_state='pending', refund_reason=NULLIF($5,''), purge_after=now()+make_interval(days=>$6)`, reason, purgeDays); err != nil {
			return err
		}
		return r.mediaEvent(ctx, tx, o, to, kind, actor, map[string]any{"reason": reason})
	})
	return o, err
}

func (r *PostgresRepository) FinishMediaRefund(ctx context.Context, id string) error {
	return r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		o, err := scanMediaOrder(tx.QueryRow(ctx, `UPDATE media_orders SET refund_state='done', updated_at=now() WHERE id=$1 AND refund_state='pending' RETURNING `+mediaOrderCols, id))
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return r.mediaEvent(ctx, tx, o, "refund_done", "system", "wallet", nil)
	})
}

// ReplyMediaInfo answers a needs_info request. The order goes back to where it was asked from: redo_in_progress when an
// accepted fix is being redone, otherwise in_progress.
func (r *PostgresRepository) ReplyMediaInfo(ctx context.Context, tenant, id, user, message string, proofs map[string]domain.MediaFileProof) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		var redo bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM media_order_fix_requests WHERE order_id=$1 AND status='accepted')`, id).Scan(&redo); err != nil {
			return err
		}
		to := domain.MediaStatusInProgress
		if redo {
			to = domain.MediaStatusRedoInProgress
		}
		if o, err = r.moveMediaOrder(ctx, tx, tenant, id, []string{domain.MediaStatusNeedsInfo}, to, ``); err != nil {
			return err
		}
		if err = attachMediaFiles(ctx, tx, o, domain.MediaRoleInput, proofs); err != nil {
			return err
		}
		if err = r.mediaEvent(ctx, tx, o, "info_replied", "customer", user, map[string]any{"message": message, "files": len(proofs)}); err != nil {
			return err
		}
		r.mediaTeamMail(ctx, tx, o, "media_team_info_replied")
		return nil
	})
	return o, err
}

func (r *PostgresRepository) CountMediaInputs(ctx context.Context, tenant, id string) (n int, err error) {
	err = r.mediaTx(ctx, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM media_order_files WHERE order_id=$1 AND role='input' AND status<>'deleted'`, id).Scan(&n)
	})
	return n, err
}

// CreateMediaFix files the single fix request. The unique order_id rejects a second one; the window is measured on the
// database clock from the last delivery. Marked files must be results that were delivered.
func (r *PostgresRepository) CreateMediaFix(ctx context.Context, tenant, id, user, reason, note string, fileIDs []string, window time.Duration) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		o, err = scanMediaOrder(tx.QueryRow(ctx, `SELECT `+mediaOrderCols+` FROM media_orders WHERE id=$1 AND tenant_id::text=$2 FOR UPDATE`, id, tenant))
		if err != nil {
			return err
		}
		if o.Status != domain.MediaStatusDelivered || o.DeliveredAt == nil {
			return domain.ErrStateConflict
		}
		var open bool
		if err = tx.QueryRow(ctx, `SELECT now() <= $1::timestamptz + make_interval(secs=>$2)`, *o.DeliveredAt, window.Seconds()).Scan(&open); err != nil {
			return err
		}
		if !open {
			return domain.ErrFixWindowClosed
		}
		var have int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM media_order_files WHERE order_id=$1 AND role='result' AND status='ready' AND delivered_at IS NOT NULL AND id::text=ANY($2)`, id, fileIDs).Scan(&have); err != nil {
			return err
		}
		if have != len(fileIDs) {
			return domain.ErrFileInvalid
		}
		tag, err := tx.Exec(ctx, `INSERT INTO media_order_fix_requests(id,tenant_id,order_id,reason,file_ids,note) VALUES(gen_random_uuid(),$1,$2,$3,$4::uuid[],$5) ON CONFLICT (order_id) DO NOTHING`,
			tenant, id, reason, fileIDs, note)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrFixAlreadyRequested
		}
		if err = bumpMediaOrder(ctx, tx, o); err != nil {
			return err
		}
		if err = r.mediaEvent(ctx, tx, o, "fix_requested", "customer", user, map[string]any{"reason": reason}); err != nil {
			return err
		}
		r.mediaTeamMail(ctx, tx, o, "media_team_fix_requested")
		return nil
	})
	return o, err
}

// ---- team ----

// AddMediaNote appends an internal note; the order must exist.
func (r *PostgresRepository) AddMediaNote(ctx context.Context, orderID, author, body string) (*domain.MediaOrderNote, error) {
	var n domain.MediaOrderNote
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO media_order_notes(tenant_id,order_id,author,body)
 SELECT tenant_id,id,$2,$3 FROM media_orders WHERE id=$1 RETURNING id,author,body,created_at`, orderID, author, body).Scan(&n.ID, &n.Author, &n.Body, &n.CreatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// ListMediaNotes returns the notes of an order, oldest first; an unknown order is ErrNotFound.
func (r *PostgresRepository) ListMediaNotes(ctx context.Context, orderID string, limit int) ([]domain.MediaOrderNote, error) {
	out := []domain.MediaOrderNote{}
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM media_orders WHERE id=$1)`, orderID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return domain.ErrNotFound
		}
		rows, err := tx.Query(ctx, `SELECT id,author,body,created_at FROM media_order_notes WHERE order_id=$1 ORDER BY id LIMIT $2`, orderID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n domain.MediaOrderNote
			if err := rows.Scan(&n.ID, &n.Author, &n.Body, &n.CreatedAt); err != nil {
				return err
			}
			out = append(out, n)
		}
		return rows.Err()
	})
	return out, err
}

func (r *PostgresRepository) ClaimMediaOrder(ctx context.Context, id, operator string) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) (err error) {
		if o, err = r.moveMediaOrder(ctx, tx, "", id, []string{domain.MediaStatusNew}, domain.MediaStatusInProgress, `, assignee=$5, claimed_at=now()`, operator); err != nil {
			return err
		}
		return r.mediaEvent(ctx, tx, o, "claimed", "operator", operator, nil)
	})
	if errors.Is(err, domain.ErrStateConflict) {
		// Same operator asking twice is a replay; anybody else lost the race.
		cur, gerr := r.GetMediaOrder(ctx, "", id)
		if gerr == nil && cur.Assignee != nil && *cur.Assignee == operator && cur.Status == domain.MediaStatusInProgress {
			return cur, nil
		}
		if gerr == nil && cur.Status == domain.MediaStatusInProgress {
			return nil, domain.ErrAlreadyClaimed
		}
	}
	return o, err
}

func (r *PostgresRepository) MediaNeedsInfo(ctx context.Context, id, operator, message string) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) (err error) {
		if o, err = r.moveMediaOrder(ctx, tx, "", id, []string{domain.MediaStatusInProgress, domain.MediaStatusRedoInProgress}, domain.MediaStatusNeedsInfo, `, info_request=$5`, message); err != nil {
			return err
		}
		if err = r.mediaEvent(ctx, tx, o, "needs_info", "operator", operator, map[string]any{"message": message}); err != nil {
			return err
		}
		return r.mediaMail(ctx, tx, o, "media_order_needs_info", map[string]any{"message": message})
	})
	return o, err
}

func (r *PostgresRepository) AttachMediaResults(ctx context.Context, id, operator string, proofs map[string]domain.MediaFileProof) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) (err error) {
		o, err = scanMediaOrder(tx.QueryRow(ctx, `SELECT `+mediaOrderCols+` FROM media_orders WHERE id=$1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if o.Status != domain.MediaStatusInProgress && o.Status != domain.MediaStatusRedoInProgress {
			return domain.ErrStateConflict
		}
		if err = attachMediaFiles(ctx, tx, o, domain.MediaRoleResult, proofs); err != nil {
			return err
		}
		if err = bumpMediaOrder(ctx, tx, o); err != nil {
			return err
		}
		return r.mediaEvent(ctx, tx, o, "results_attached", "operator", operator, map[string]any{"files": len(proofs)})
	})
	return o, err
}

func (r *PostgresRepository) DeliverMediaOrder(ctx context.Context, id, operator, note string, purgeDays int) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) (err error) {
		var results int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM media_order_files WHERE order_id=$1 AND role='result' AND status='ready'`, id).Scan(&results); err != nil {
			return err
		}
		if o, err = r.moveMediaOrder(ctx, tx, "", id, []string{domain.MediaStatusInProgress, domain.MediaStatusRedoInProgress}, domain.MediaStatusDelivered,
			`, delivered_at=now(), delivery_note=NULLIF($5,''), purge_after=now()+make_interval(days=>$6), info_request=NULL`, note, purgeDays); err != nil {
			return err
		}
		if results == 0 {
			return domain.ErrFileInvalid // rolls the move back: nothing to deliver yet
		}
		// Every attached result becomes visible to the customer at this moment, never earlier.
		if _, err = tx.Exec(ctx, `UPDATE media_order_files SET delivered_at=now() WHERE order_id=$1 AND role='result' AND status='ready' AND delivered_at IS NULL`, id); err != nil {
			return err
		}
		if err = r.mediaEvent(ctx, tx, o, "delivered", "operator", operator, map[string]any{"results": results}); err != nil {
			return err
		}
		return r.mediaMail(ctx, tx, o, "media_order_delivered", nil)
	})
	return o, err
}

func (r *PostgresRepository) DecideMediaFix(ctx context.Context, id, operator string, accept bool, reason string) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) (err error) {
		o, err = scanMediaOrder(tx.QueryRow(ctx, `SELECT `+mediaOrderCols+` FROM media_orders WHERE id=$1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		status := domain.FixRejected
		if accept {
			status = domain.FixAccepted
		}
		tag, err := tx.Exec(ctx, `UPDATE media_order_fix_requests SET status=$2, decision_reason=NULLIF($3,''), decided_by=$4, decided_at=now() WHERE order_id=$1 AND status='requested'`, id, status, reason, operator)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 || o.Status != domain.MediaStatusDelivered {
			return domain.ErrStateConflict
		}
		if accept {
			// Clearing purge_after is what makes a fix acceptance win against the retention sweeper.
			if o, err = r.moveMediaOrder(ctx, tx, "", id, []string{domain.MediaStatusDelivered}, domain.MediaStatusRedoInProgress, `, purge_after=NULL`); err != nil {
				return err
			}
		} else if err = bumpMediaOrder(ctx, tx, o); err != nil {
			return err
		}
		if err = r.mediaEvent(ctx, tx, o, "fix_"+status, "operator", operator, map[string]any{"reason": reason}); err != nil {
			return err
		}
		return r.mediaMail(ctx, tx, o, "media_order_fix_decided", map[string]any{"decision": status, "reason": reason})
	})
	return o, err
}

// ---- sweeper ----

func (r *PostgresRepository) PendingMediaRefunds(ctx context.Context, limit int) ([]domain.MediaOrder, error) {
	var out []domain.MediaOrder
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+mediaOrderCols+` FROM media_orders WHERE refund_state='pending' AND updated_at < now() - interval '1 minute' ORDER BY updated_at LIMIT $1`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			o, err := scanMediaOrder(rows)
			if err != nil {
				return err
			}
			out = append(out, *o)
		}
		return rows.Err()
	})
	return out, err
}

// MediaPurgeCandidates lists files that look deletable: unattached uploads (pending, with or without an order) older than
// orphanAfter and ready files of orders whose retention ended. It only proposes; PurgeMediaFile
// decides, because the world may change between the two.
func (r *PostgresRepository) MediaPurgeCandidates(ctx context.Context, orphanAfter time.Duration, limit int) ([]domain.MediaOrderFile, error) {
	var out []domain.MediaOrderFile
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+mediaFileCols+` FROM media_order_files f WHERE
			(f.status='pending' AND f.created_at < now() - make_interval(secs=>$1))
			OR (f.status='ready' AND EXISTS (SELECT 1 FROM media_orders o WHERE o.id=f.order_id AND o.purge_after <= now()))
			ORDER BY f.created_at, f.id LIMIT $2`, orphanAfter.Seconds(), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			f, err := scanMediaFile(rows)
			if err != nil {
				return err
			}
			out = append(out, *f)
		}
		return rows.Err()
	})
	return out, err
}

// PurgeMediaFile deletes one file in a single transaction: it takes the order's row lock (the same lock a fix acceptance
// takes), re-checks the reason the file was proposed for, claims the row, runs del (the S3 delete) and records the deletion.
// If del fails the transaction rolls back, which undoes the claim. A fix acceptance that holds the lock first clears
// purge_after, so the re-check finds nothing to delete; one that arrives later waits for the delete to finish.
func (r *PostgresRepository) PurgeMediaFile(ctx context.Context, f domain.MediaOrderFile, orphanAfter time.Duration, del func(context.Context) error) (bool, error) {
	purged := false
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		// An S3 stall must not hold the order lock for long: both waits are bounded and a timeout just ends this pass.
		if _, err := tx.Exec(ctx, `SELECT set_config('lock_timeout','5s',true), set_config('statement_timeout','60s',true)`); err != nil {
			return err
		}
		if f.OrderID != nil {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM media_orders WHERE id=$1 FOR UPDATE`, *f.OrderID); err != nil {
				return err
			}
		}
		var query string
		var args []any
		switch f.Status {
		case domain.FileStatusPending:
			query = `UPDATE media_order_files SET status='deleting', deleting_since=now() WHERE id=$1 AND status='pending' AND created_at < now() - make_interval(secs=>$2)`
			args = []any{f.ID, orphanAfter.Seconds()}
		case domain.FileStatusReady:
			query = `UPDATE media_order_files f SET status='deleting', deleting_since=now() WHERE f.id=$1 AND f.status='ready'
				AND EXISTS (SELECT 1 FROM media_orders o WHERE o.id=f.order_id AND o.purge_after <= now())`
			args = []any{f.ID}
		default:
			return nil
		}
		tag, err := tx.Exec(ctx, query, args...)
		if err != nil || tag.RowsAffected() != 1 {
			return err
		}
		if err = del(ctx); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE media_order_files SET status='deleted', deleted_at=now() WHERE id=$1`, f.ID); err != nil {
			return err
		}
		purged = true
		if f.OrderID == nil {
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE media_orders o SET files_purged_at=now() WHERE o.id=$1 AND o.files_purged_at IS NULL AND o.purge_after <= now()
			AND NOT EXISTS (SELECT 1 FROM media_order_files WHERE order_id=o.id AND status<>'deleted')`, *f.OrderID)
		return err
	})
	if err != nil {
		purged = false
	}
	return purged, err
}
