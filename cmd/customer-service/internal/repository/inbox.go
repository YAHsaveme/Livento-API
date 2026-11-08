package repository

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

const inboxAllowed = `SELECT EXISTS(SELECT 1 FROM tenant_members m JOIN users u ON u.id=m.user_id WHERE m.tenant_id=$1 AND m.user_id=$2 AND u.is_active)`

func (r *PostgresRepository) inboxScope(ctx context.Context, tenant, user string) (pgx.Tx, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `SELECT set_config('app.current_tenant',$1,true),set_config('app.current_user_id',$2,true)`, tenant, user); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	var allowed bool
	if err = tx.QueryRow(ctx, inboxAllowed, tenant, user).Scan(&allowed); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	if !allowed {
		_ = tx.Rollback(ctx)
		return nil, domain.ErrForbidden
	}
	return tx, nil
}

const inboxVisible = `tenant_id=$1 AND recipient_user_id=$2 AND resolved_at IS NULL AND expires_at>CURRENT_TIMESTAMP`

func unreadInbox(ctx context.Context, tx pgx.Tx, tenant, user string) (int64, error) {
	var count int64
	err := tx.QueryRow(ctx, `SELECT count(*) FROM notification_inbox WHERE `+inboxVisible+` AND read_at IS NULL`, tenant, user).Scan(&count)
	return count, err
}
func (r *PostgresRepository) ListInbox(ctx context.Context, tenant, user string, limit int, cursor *domain.InboxCursor) (*domain.InboxPage, error) {
	tx, err := r.inboxScope(ctx, tenant, user)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	query := `SELECT id,kind,resource_id,context_label,created_at,read_at,expires_at,outcome FROM notification_inbox WHERE ` + inboxVisible
	args := []any{tenant, user, limit + 1}
	if cursor != nil {
		query += ` AND (created_at,id)<($4,$5)`
		args = append(args, cursor.CreatedAt, cursor.ID)
	}
	query += ` ORDER BY created_at DESC,id DESC LIMIT $3`
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	items := []domain.InboxNotification{}
	for rows.Next() {
		var n domain.InboxNotification
		var label string
		if err = rows.Scan(&n.ID, &n.Kind, &n.Action.ResourceID, &label, &n.CreatedAt, &n.ReadAt, &n.ExpiresAt, &n.Outcome); err != nil {
			rows.Close()
			return nil, err
		}
		renderInbox(&n, label)
		items = append(items, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	page := &domain.InboxPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[len(page.Items)-1]
		page.NextCursor = (domain.InboxCursor{CreatedAt: last.CreatedAt, ID: last.ID}).Encode()
	}
	page.UnreadCount, err = unreadInbox(ctx, tx, tenant, user)
	if err != nil {
		return nil, err
	}
	return page, tx.Commit(ctx)
}
func (r *PostgresRepository) ReadInbox(ctx context.Context, tenant, user, id string) (*domain.InboxReadResult, error) {
	tx, err := r.inboxScope(ctx, tenant, user)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	out := &domain.InboxReadResult{ID: id}
	err = tx.QueryRow(ctx, `UPDATE notification_inbox SET read_at=COALESCE(read_at,CURRENT_TIMESTAMP) WHERE `+inboxVisible+` AND id=$3 RETURNING read_at`, tenant, user, id).Scan(&out.ReadAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	out.UnreadCount, err = unreadInbox(ctx, tx, tenant, user)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}
func renderInbox(n *domain.InboxNotification, label string) {
	n.DataOrigin = "operational"
	n.Severity = "info"
	switch n.Kind {
	case "payment_received":
		n.Title = "Đã ghi nhận thanh toán"
		n.PlainText = "Livento đã ghi nhận thanh toán của workspace. Mở lịch sử để đối chiếu đơn."
		n.Action.Kind = "billing"
	case "credit_granted":
		n.Title = "Đã cộng phút live"
		n.PlainText = "Phút live đã được cộng cho workspace. Xem số dư và lịch sử sử dụng."
		n.Action.Kind = "usage"
	case "balance_low":
		n.Title = "Phút live sắp hết"
		n.PlainText = "Kiểm tra số dư trước buổi live tiếp theo."
		n.Action.Kind = "usage"
		n.Severity = "warning"
	case "credit_exhausted":
		n.Title = "Đã hết phút live"
		n.PlainText = "Kiểm tra số dư và mua thêm phút live trước khi bắt đầu phiên mới."
		n.Action.Kind = "usage"
		n.Severity = "error"
	case "session_ended":
		n.Title = domain.SessionOutcomeTitle(n.Outcome)
		n.PlainText = "Xem lịch sử để kiểm tra kết quả và số phút đã ghi nhận."
		n.Action.Kind = "history"
	case "facebook_expiring":
		n.Title = "Kết nối Facebook sắp hết hạn"
		n.PlainText = label + ": quyền truy cập sắp hết hạn. Kiểm tra và kết nối lại trước khi live."
		n.Action.Kind = "connections"
		n.Severity = "warning"
	case "facebook_expired":
		n.Title = "Kết nối Facebook cần kiểm tra"
		n.PlainText = label + ": quyền truy cập đã hết hạn hoặc được ghi nhận cần kết nối lại."
		n.Action.Kind = "connections"
		n.Severity = "error"
	}
}
