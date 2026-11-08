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

const mediaOrderCols = `id::text, tenant_id::text, created_by::text, order_type, quantity, credit_amount, form, status,
	idempotency_key, request_hash, consume_key, assignee::text, claimed_at, info_request, delivery_note, delivered_at,
	purge_after, files_purged_at, refund_state, refund_reason, version, created_at, updated_at`

const mediaFileCols = `id::text, tenant_id::text, order_id::text, role, object_key, file_name, content_type, size_bytes,
	status, uploaded_by, created_at, ready_at, deleted_at`

func scanMediaOrder(row pgx.Row) (*domain.MediaOrder, error) {
	var o domain.MediaOrder
	err := row.Scan(&o.ID, &o.TenantID, &o.CreatedBy, &o.OrderType, &o.Quantity, &o.CreditAmount, &o.Form, &o.Status,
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
		&f.Status, &f.UploadedBy, &f.CreatedAt, &f.ReadyAt, &f.DeletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return &f, err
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
	payload := map[string]any{"order_code": domain.OrderCode(o.ID), "order_type": o.OrderType, "quantity": o.Quantity, "credit_amount": o.CreditAmount}
	for k, v := range extra {
		payload[k] = v
	}
	return r.mediaNotifier.MediaOrderEvent(ctx, tx, o.TenantID, template, payload, fmt.Sprintf("%s:%d", o.ID, o.Version))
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

// attachMediaFiles marks verified uploads ready (and binds customer inputs to the order); every id must match one row.
func attachMediaFiles(ctx context.Context, tx pgx.Tx, o *domain.MediaOrder, role string, sizes map[string]int64) error {
	for id, size := range sizes {
		tag, err := tx.Exec(ctx, `UPDATE media_order_files SET order_id=$2, status='ready', ready_at=now(), size_bytes=$3
			WHERE id=$1 AND tenant_id=$4 AND role=$5 AND status='pending' AND (order_id IS NULL OR order_id=$2)`, id, o.ID, size, o.TenantID, role)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return domain.ErrFileInvalid
		}
	}
	return nil
}

func (r *PostgresRepository) InsertMediaOrder(ctx context.Context, o *domain.MediaOrder, sizes map[string]int64) error {
	err := r.mediaTx(ctx, o.TenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO media_orders(id,tenant_id,created_by,order_type,quantity,credit_amount,form,idempotency_key,request_hash,consume_key)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, o.ID, o.TenantID, o.CreatedBy, o.OrderType, o.Quantity, o.CreditAmount, []byte(o.Form), o.IdempotencyKey, o.RequestHash, o.ConsumeKey)
		if err != nil {
			return err
		}
		if err = attachMediaFiles(ctx, tx, o, domain.MediaRoleInput, sizes); err != nil {
			return err
		}
		if err = r.mediaEvent(ctx, tx, o, "created", "customer", o.CreatedBy, map[string]any{"credit": o.CreditAmount}); err != nil {
			return err
		}
		o.Version = 1
		return r.mediaMail(ctx, tx, o, "media_order_received", nil)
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

// GetMediaOrder reads one order with its files, fix request and history. tenant == "" is the team scope.
func (r *PostgresRepository) GetMediaOrder(ctx context.Context, tenant, id string) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		if o, err = scanMediaOrder(tx.QueryRow(ctx, `SELECT `+mediaOrderCols+` FROM media_orders WHERE id=$1 AND ($2='' OR tenant_id::text=$2)`, id, tenant)); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+mediaFileCols+` FROM media_order_files WHERE order_id=$1 AND status<>'pending' ORDER BY created_at,id`, id)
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

// GetMediaFile returns one file of the order (any status except pending: an unverified upload is not downloadable).
func (r *PostgresRepository) GetMediaFile(ctx context.Context, tenant, orderID, fileID string) (*domain.MediaOrderFile, error) {
	var f *domain.MediaOrderFile
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		f, err = scanMediaFile(tx.QueryRow(ctx, `SELECT `+mediaFileCols+` FROM media_order_files WHERE id=$1 AND order_id=$2 AND status<>'pending' AND ($3='' OR tenant_id::text=$3)`, fileID, orderID, tenant))
		return err
	})
	return f, err
}

// BeginMediaRefund moves the order to cancelled/refunded and marks the credit return pending; the caller then returns the
// credit and calls FinishMediaRefund. A retry after a crash finds refund_state='pending' and repeats only the return.
func (r *PostgresRepository) BeginMediaRefund(ctx context.Context, tenant, id string, from []string, to, kind, actor, reason string, purgeDays int) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		if o, err = r.moveMediaOrder(ctx, tx, tenant, id, from, to,
			`, refund_state='pending', refund_reason=NULLIF($5,''), purge_after=now()+make_interval(days=>$6)`, reason, purgeDays); err != nil {
			return err
		}
		if err = r.mediaEvent(ctx, tx, o, to, kind, actor, map[string]any{"reason": reason}); err != nil {
			return err
		}
		return nil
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

func (r *PostgresRepository) ReplyMediaInfo(ctx context.Context, tenant, id, user, message string, sizes map[string]int64) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, tenant, func(tx pgx.Tx) (err error) {
		if o, err = r.moveMediaOrder(ctx, tx, tenant, id, []string{domain.MediaStatusNeedsInfo}, domain.MediaStatusInProgress, ``); err != nil {
			return err
		}
		if err = attachMediaFiles(ctx, tx, o, domain.MediaRoleInput, sizes); err != nil {
			return err
		}
		return r.mediaEvent(ctx, tx, o, "info_replied", "customer", user, map[string]any{"message": message, "files": len(sizes)})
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
// database clock from the last delivery.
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
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM media_order_files WHERE order_id=$1 AND role='result' AND status='ready' AND id::text=ANY($2)`, id, fileIDs).Scan(&have); err != nil {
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
		return r.mediaEvent(ctx, tx, o, "fix_requested", "customer", user, map[string]any{"reason": reason})
	})
	return o, err
}

// ---- team ----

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

func (r *PostgresRepository) AttachMediaResults(ctx context.Context, id, operator string, sizes map[string]int64) (*domain.MediaOrder, error) {
	var o *domain.MediaOrder
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) (err error) {
		o, err = scanMediaOrder(tx.QueryRow(ctx, `SELECT `+mediaOrderCols+` FROM media_orders WHERE id=$1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if o.Status != domain.MediaStatusInProgress && o.Status != domain.MediaStatusRedoInProgress {
			return domain.ErrStateConflict
		}
		if err = attachMediaFiles(ctx, tx, o, domain.MediaRoleResult, sizes); err != nil {
			return err
		}
		return r.mediaEvent(ctx, tx, o, "results_attached", "operator", operator, map[string]any{"files": len(sizes)})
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
			if o, err = r.moveMediaOrder(ctx, tx, "", id, []string{domain.MediaStatusDelivered}, domain.MediaStatusRedoInProgress, `, purge_after=NULL`); err != nil {
				return err
			}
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

// MediaFilesToPurge lists live files of orders whose retention ended, plus unattached uploads older than orphanAfter.
func (r *PostgresRepository) MediaFilesToPurge(ctx context.Context, orphanAfter time.Duration, limit int) ([]domain.MediaOrderFile, error) {
	var out []domain.MediaOrderFile
	err := r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+mediaFileCols+` FROM media_order_files f WHERE f.status<>'deleted' AND (
			(f.order_id IS NULL AND f.created_at < now() - make_interval(secs=>$1))
			OR EXISTS (SELECT 1 FROM media_orders o WHERE o.id=f.order_id AND o.purge_after <= now()))
			ORDER BY f.created_at LIMIT $2`, orphanAfter.Seconds(), limit)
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

// MarkMediaFileDeleted records the S3 deletion and stamps the order once none of its files is left.
func (r *PostgresRepository) MarkMediaFileDeleted(ctx context.Context, f domain.MediaOrderFile) error {
	return r.mediaTx(ctx, "", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE media_order_files SET status='deleted', deleted_at=now() WHERE id=$1 AND status<>'deleted'`, f.ID); err != nil {
			return err
		}
		if f.OrderID == nil {
			return nil
		}
		_, err := tx.Exec(ctx, `UPDATE media_orders o SET files_purged_at=now() WHERE o.id=$1 AND o.files_purged_at IS NULL AND o.purge_after <= now()
			AND NOT EXISTS (SELECT 1 FROM media_order_files WHERE order_id=o.id AND status<>'deleted')`, *f.OrderID)
		return err
	})
}
