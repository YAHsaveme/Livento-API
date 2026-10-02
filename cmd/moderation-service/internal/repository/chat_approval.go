package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
)

var _ domain.ChatApprovalStore = (*PostgresQueueRepository)(nil)

const chatApprovalColumns = `
	id, tenant_id, item_id, session_id, approved_event_id, correlation_id,
	platform, platform_account_id, external_session_id, received_at, payload,
	status, reason, attempts, last_error, created_at, decided_at, published_at`

func insertChatApproval(ctx context.Context, tx pgx.Tx, approval *domain.ChatApproval) error {
	payload, err := marshalObject(approval.Payload)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO moderation_chat_approvals (
			id, tenant_id, item_id, session_id, approved_event_id, correlation_id,
			platform, platform_account_id, external_session_id, received_at,
			payload, status, created_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		approval.ID, approval.TenantID, approval.ItemID, approval.SessionID,
		approval.ApprovedEventID, nullableString(approval.CorrelationID),
		approval.Platform, approval.PlatformAccountID, approval.ExternalSessionID,
		nullableTime(approval.ReceivedAt), payload,
		string(domain.ChatApprovalAwaiting), approval.CreatedAt,
	)
	if isUniqueViolation(err) {
		return domain.ErrDuplicateItem
	}
	return err
}

func (r *PostgresQueueRepository) CreateChatGateItem(ctx context.Context, item *domain.ModerationQueueItem, event *domain.QueueEvent, approval *domain.ChatApproval) error {
	return r.create(ctx, item, event, approval)
}

func scanChatApproval(row pgx.Row, extra ...any) (*domain.ChatApproval, error) {
	var approval domain.ChatApproval
	var correlationID, reason, lastError sql.NullString
	var receivedAt, decidedAt, publishedAt sql.NullTime
	var payload []byte
	var status string
	dest := []any{
		&approval.ID, &approval.TenantID, &approval.ItemID, &approval.SessionID,
		&approval.ApprovedEventID, &correlationID, &approval.Platform,
		&approval.PlatformAccountID, &approval.ExternalSessionID, &receivedAt, &payload,
		&status, &reason, &approval.Attempts, &lastError, &approval.CreatedAt, &decidedAt, &publishedAt,
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(payload, &approval.Payload); err != nil {
		return nil, err
	}
	approval.Status = domain.ChatApprovalStatus(status)
	approval.CorrelationID = correlationID.String
	approval.Reason = reason.String
	approval.LastError = lastError.String
	approval.ReceivedAt = nullTimePtr(receivedAt)
	approval.DecidedAt = nullTimePtr(decidedAt)
	approval.PublishedAt = nullTimePtr(publishedAt)
	return &approval, nil
}

func (r *PostgresQueueRepository) GetChatApproval(ctx context.Context, tenantID, itemID string) (*domain.ChatApproval, error) {
	approval, err := scanChatApproval(r.db.QueryRow(ctx,
		`SELECT `+chatApprovalColumns+` FROM moderation_chat_approvals WHERE tenant_id = $1 AND item_id = $2`,
		tenantID, itemID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrChatApprovalNotFound
	}
	return approval, err
}

func (r *PostgresQueueRepository) GetChatSessionState(ctx context.Context, tenantID, sessionID string) (domain.ChatSessionState, error) {
	var state domain.ChatSessionState
	err := r.db.QueryRow(ctx, `
		SELECT status, platform, COALESCE(platform_account_id, ''), COALESCE(external_session_id, '')
		FROM stream_sessions
		WHERE tenant_id = $1 AND id = $2`, tenantID, sessionID,
	).Scan(&state.Status, &state.Platform, &state.PlatformAccountID, &state.ExternalSessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ChatSessionState{}, nil
	}
	if err != nil {
		return domain.ChatSessionState{}, err
	}
	state.Found = true
	return state, nil
}

func (r *PostgresQueueRepository) DecideChatApproval(ctx context.Context, item *domain.ModerationQueueItem, expectedFrom domain.QueueStatus, event *domain.QueueEvent, decision domain.ChatApprovalDecision) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := updateQueueItem(ctx, tx, item, expectedFrom); err != nil {
		return err
	}
	if err := insertEvent(ctx, tx, event); err != nil {
		return err
	}
	if decision.Approval != nil {
		payload, err := marshalObject(decision.Payload)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE moderation_chat_approvals
			SET status = $2, reason = $3, payload = $4, decided_at = $5
			WHERE id = $1 AND status = 'awaiting'`,
			decision.Approval.ID, string(decision.Status), nullableString(decision.Reason), payload, decision.DecidedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrTerminalStatus
		}
	}
	if decision.NotDeliveredEvent != nil {
		if err := insertEvent(ctx, tx, decision.NotDeliveredEvent); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (r *PostgresQueueRepository) ClaimChatApprovals(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]*domain.ChatApproval, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := r.db.Query(ctx, `
		UPDATE moderation_chat_approvals
		SET attempts = attempts + 1, claimed_until = $2
		WHERE id IN (
			SELECT id FROM moderation_chat_approvals
			WHERE status = 'pending' AND (claimed_until IS NULL OR claimed_until <= $1)
			ORDER BY created_at
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		RETURNING `+chatApprovalColumns+`,
			COALESCE((SELECT q.deleted_at IS NOT NULL FROM moderation_queue_items q
				WHERE q.id = moderation_chat_approvals.item_id), false)`, now, now.Add(lease), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claimed []*domain.ChatApproval
	for rows.Next() {
		var deleted bool
		approval, err := scanChatApproval(rows, &deleted)
		if err != nil {
			return nil, err
		}
		approval.ItemDeleted = deleted
		claimed = append(claimed, approval)
	}
	return claimed, rows.Err()
}

func (r *PostgresQueueRepository) CompletePublishedChatApproval(ctx context.Context, id string, now time.Time) error {
	_, err := r.db.Exec(ctx, `
		UPDATE moderation_chat_approvals
		SET status = 'published', published_at = $2, claimed_until = NULL, last_error = NULL
		WHERE id = $1 AND status = 'pending'`, id, now)
	return err
}

func (r *PostgresQueueRepository) CompleteNotDeliveredChatApproval(ctx context.Context, id, reason string, event *domain.QueueEvent, now time.Time) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE moderation_chat_approvals
		SET status = 'not_delivered', reason = $2, claimed_until = NULL, last_error = NULL
		WHERE id = $1 AND status = 'pending'`, id, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil // already resolved by a concurrent relay
	}
	if err := insertEvent(ctx, tx, event); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresQueueRepository) FailChatApproval(ctx context.Context, id, lastError string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE moderation_chat_approvals SET last_error = $2
		WHERE id = $1 AND status = 'pending'`, id, lastError)
	return err
}

func (r *PostgresQueueRepository) CountPendingChatApprovals(ctx context.Context) (int, error) {
	var n int
	err := r.db.QueryRow(ctx, `SELECT count(*) FROM moderation_chat_approvals WHERE status = 'pending'`).Scan(&n)
	return n, err
}

// resolveDeletedChatApproval turns a pending (approved, unpublished) ledger row
// of a just-deleted item into not_delivered(item_deleted) with an audit event.
func resolveDeletedChatApproval(ctx context.Context, tx pgx.Tx, tenantID, itemID, actorID string, now time.Time) error {
	var eventID string
	err := tx.QueryRow(ctx, `
		UPDATE moderation_chat_approvals
		SET status = 'not_delivered', reason = $3, claimed_until = NULL, last_error = NULL
		WHERE tenant_id = $1 AND item_id = $2 AND status = 'pending'
		RETURNING approved_event_id`, tenantID, itemID, domain.NotDeliveredItemDeleted).Scan(&eventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return insertEvent(ctx, tx, &domain.QueueEvent{
		ID:         uuid.NewString(),
		TenantID:   tenantID,
		ItemID:     itemID,
		EventType:  domain.EventApprovedNotDelivered,
		FromStatus: domain.StatusApproved,
		ToStatus:   domain.StatusApproved,
		ActorID:    actorID,
		Reason:     domain.NotDeliveredItemDeleted,
		Metadata: map[string]any{
			"reason": domain.NotDeliveredItemDeleted, "stage": "delete",
			"approved_event_id": eventID, "delivered": false,
		},
		OccurredAt: now,
	})
}
