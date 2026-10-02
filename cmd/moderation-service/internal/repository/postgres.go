package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
)

const queueItemColumns = `
	id, tenant_id, session_id, platform, source_type, source_id,
	external_event_id, idempotency_key, subject_type, subject_id,
	author_id, author_username, content_text, content_language,
	content_hash, categories, severity, priority, status, risk_score,
	policy_reason, reviewer_id, decision_reason, decision_metadata,
	metadata, due_at, reviewed_at, created_by, updated_by, deleted_by,
	created_at, updated_at, deleted_at`

const queueEventColumns = `
	id, tenant_id, item_id, event_type, from_status, to_status,
	actor_id, reason, metadata, occurred_at`

type PostgresQueueRepository struct {
	db *pgxpool.Pool
}

func NewPostgresQueueRepository(db *pgxpool.Pool) *PostgresQueueRepository {
	return &PostgresQueueRepository{db: db}
}

func (r *PostgresQueueRepository) Create(ctx context.Context, item *domain.ModerationQueueItem, event *domain.QueueEvent) error {
	return r.create(ctx, item, event, nil)
}

// create inserts the item and its event, plus the awaiting chat approval
// ledger row when one is supplied, in one transaction.
func (r *PostgresQueueRepository) create(ctx context.Context, item *domain.ModerationQueueItem, event *domain.QueueEvent, approval *domain.ChatApproval) error {
	categoriesJSON, err := json.Marshal(nonNilStringSlice(item.Categories))
	if err != nil {
		return err
	}
	metadataJSON, err := marshalObject(item.Metadata)
	if err != nil {
		return err
	}
	decisionMetadataJSON, err := marshalObject(item.DecisionMetadata)
	if err != nil {
		return err
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	query := `
		INSERT INTO moderation_queue_items (
			id, tenant_id, session_id, platform, source_type, source_id,
			external_event_id, idempotency_key, subject_type, subject_id,
			author_id, author_username, content_text, content_language,
			content_hash, categories, severity, priority, status, risk_score,
			policy_reason, reviewer_id, decision_reason, decision_metadata,
			metadata, due_at, reviewed_at, created_by, updated_by,
			created_at, updated_at
		)
		VALUES (
			$1, $2, $3, $4, $5, $6,
			$7, $8, $9, $10,
			$11, $12, $13, $14,
			$15, $16, $17, $18, $19, $20,
			$21, $22, $23, $24,
			$25, $26, $27, $28, $29,
			$30, $31
		)`

	_, err = tx.Exec(ctx, query,
		item.ID,
		item.TenantID,
		nullableString(item.SessionID),
		item.Platform,
		item.SourceType,
		nullableString(item.SourceID),
		nullableString(item.ExternalEventID),
		nullableString(item.IdempotencyKey),
		item.SubjectType,
		nullableString(item.SubjectID),
		nullableString(item.AuthorID),
		nullableString(item.AuthorUsername),
		item.ContentText,
		nullableString(item.ContentLanguage),
		item.ContentHash,
		categoriesJSON,
		item.Severity,
		item.Priority,
		item.Status,
		nullableFloat(item.RiskScore),
		nullableString(item.PolicyReason),
		nullableString(item.ReviewerID),
		nullableString(item.DecisionReason),
		decisionMetadataJSON,
		metadataJSON,
		nullableTime(item.DueAt),
		nullableTime(item.ReviewedAt),
		nullableString(item.CreatedBy),
		nullableString(item.UpdatedBy),
		item.CreatedAt,
		item.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return domain.ErrDuplicateItem
		}
		return err
	}
	if err := insertEvent(ctx, tx, event); err != nil {
		return err
	}
	if approval != nil {
		if err := insertChatApproval(ctx, tx, approval); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (r *PostgresQueueRepository) Get(ctx context.Context, tenantID, itemID string, includeDeleted bool) (*domain.ModerationQueueItem, error) {
	clauses := []string{"tenant_id = $1", "id = $2"}
	if !includeDeleted {
		clauses = append(clauses, "deleted_at IS NULL")
	}
	query := fmt.Sprintf("SELECT %s FROM moderation_queue_items WHERE %s", queueItemColumns, strings.Join(clauses, " AND "))
	item, err := scanQueueItem(r.db.QueryRow(ctx, query, tenantID, itemID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrQueueItemNotFound
		}
		return nil, err
	}
	return item, nil
}

func (r *PostgresQueueRepository) GetByIdempotencyKey(ctx context.Context, tenantID, idempotencyKey string) (*domain.ModerationQueueItem, error) {
	query := fmt.Sprintf(`
		SELECT %s
		FROM moderation_queue_items
		WHERE tenant_id = $1 AND idempotency_key = $2 AND deleted_at IS NULL`, queueItemColumns)
	item, err := scanQueueItem(r.db.QueryRow(ctx, query, tenantID, idempotencyKey))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrQueueItemNotFound
		}
		return nil, err
	}
	return item, nil
}

func (r *PostgresQueueRepository) GetBySource(ctx context.Context, tenantID string, sourceType domain.QueueSourceType, sourceID string) (*domain.ModerationQueueItem, error) {
	query := fmt.Sprintf(`
		SELECT %s
		FROM moderation_queue_items
		WHERE tenant_id = $1 AND source_type = $2 AND source_id = $3 AND deleted_at IS NULL`, queueItemColumns)
	item, err := scanQueueItem(r.db.QueryRow(ctx, query, tenantID, sourceType, sourceID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, domain.ErrQueueItemNotFound
		}
		return nil, err
	}
	return item, nil
}

func (r *PostgresQueueRepository) List(ctx context.Context, filter domain.ListQueueItemsFilter) ([]*domain.ModerationQueueItem, error) {
	args := []any{filter.TenantID}
	clauses := []string{"tenant_id = $1"}
	if !filter.IncludeDeleted {
		clauses = append(clauses, "deleted_at IS NULL")
	}
	if filter.SessionID != "" {
		args = append(args, filter.SessionID)
		clauses = append(clauses, fmt.Sprintf("session_id = $%d", len(args)))
	}
	if filter.Status != "" {
		args = append(args, filter.Status)
		clauses = append(clauses, fmt.Sprintf("status = $%d", len(args)))
	}
	if filter.Severity != "" {
		args = append(args, filter.Severity)
		clauses = append(clauses, fmt.Sprintf("severity = $%d", len(args)))
	}
	if filter.SourceType != "" {
		args = append(args, filter.SourceType)
		clauses = append(clauses, fmt.Sprintf("source_type = $%d", len(args)))
	}
	if filter.Platform != "" {
		args = append(args, filter.Platform)
		clauses = append(clauses, fmt.Sprintf("platform = $%d", len(args)))
	}
	if filter.ReviewerID != "" {
		args = append(args, filter.ReviewerID)
		clauses = append(clauses, fmt.Sprintf("reviewer_id = $%d", len(args)))
	}
	if strings.TrimSpace(filter.Search) != "" {
		args = append(args, "%"+strings.TrimSpace(filter.Search)+"%")
		clauses = append(clauses, fmt.Sprintf("(content_text ILIKE $%d OR policy_reason ILIKE $%d)", len(args), len(args)))
	}

	args = append(args, filter.Limit)
	limitPlaceholder := len(args)
	args = append(args, filter.Offset)
	offsetPlaceholder := len(args)

	query := fmt.Sprintf(`
		SELECT %s
		FROM moderation_queue_items
		WHERE %s
		ORDER BY
			CASE severity
				WHEN 'critical' THEN 4
				WHEN 'high' THEN 3
				WHEN 'medium' THEN 2
				ELSE 1
			END DESC,
			priority DESC,
			created_at DESC
		LIMIT $%d OFFSET $%d`,
		queueItemColumns,
		strings.Join(clauses, " AND "),
		limitPlaceholder,
		offsetPlaceholder,
	)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]*domain.ModerationQueueItem, 0)
	for rows.Next() {
		item, err := scanQueueItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r *PostgresQueueRepository) Update(ctx context.Context, item *domain.ModerationQueueItem, event *domain.QueueEvent) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := updateQueueItem(ctx, tx, item, ""); err != nil {
		return err
	}
	if err := insertEvent(ctx, tx, event); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// updateQueueItem writes the mutable item fields. A non-empty expectedFrom makes
// the write conditional on the current status so concurrent decisions cannot both win.
func updateQueueItem(ctx context.Context, tx pgx.Tx, item *domain.ModerationQueueItem, expectedFrom domain.QueueStatus) error {
	categoriesJSON, err := json.Marshal(nonNilStringSlice(item.Categories))
	if err != nil {
		return err
	}
	metadataJSON, err := marshalObject(item.Metadata)
	if err != nil {
		return err
	}
	decisionMetadataJSON, err := marshalObject(item.DecisionMetadata)
	if err != nil {
		return err
	}

	query := `
		UPDATE moderation_queue_items
		SET categories = $1,
			severity = $2,
			priority = $3,
			status = $4,
			risk_score = $5,
			policy_reason = $6,
			reviewer_id = $7,
			decision_reason = $8,
			decision_metadata = $9,
			metadata = $10,
			due_at = $11,
			reviewed_at = $12,
			updated_by = $13,
			updated_at = $14
		WHERE tenant_id = $15 AND id = $16 AND deleted_at IS NULL
			AND ($17 = '' OR status = $17)`
	tag, err := tx.Exec(ctx, query,
		categoriesJSON,
		item.Severity,
		item.Priority,
		item.Status,
		nullableFloat(item.RiskScore),
		nullableString(item.PolicyReason),
		nullableString(item.ReviewerID),
		nullableString(item.DecisionReason),
		decisionMetadataJSON,
		metadataJSON,
		nullableTime(item.DueAt),
		nullableTime(item.ReviewedAt),
		nullableString(item.UpdatedBy),
		item.UpdatedAt,
		item.TenantID,
		item.ID,
		string(expectedFrom),
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if expectedFrom != "" {
			return domain.ErrTerminalStatus
		}
		return domain.ErrQueueItemNotFound
	}
	return nil
}

func (r *PostgresQueueRepository) SoftDelete(ctx context.Context, tenantID, itemID, actorID string, now time.Time, event *domain.QueueEvent) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	query := `
		UPDATE moderation_queue_items
		SET status = $1,
			deleted_by = $2,
			deleted_at = $3,
			updated_by = $2,
			updated_at = $3
		WHERE tenant_id = $4 AND id = $5 AND deleted_at IS NULL`
	tag, err := tx.Exec(ctx, query, domain.StatusCancelled, nullableString(actorID), now, tenantID, itemID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrQueueItemNotFound
	}
	if err := insertEvent(ctx, tx, event); err != nil {
		return err
	}
	// A manual approval that is still waiting for the relay must not publish a
	// deleted item: resolve it as an audited non-delivery in this transaction.
	if err := resolveDeletedChatApproval(ctx, tx, tenantID, itemID, actorID, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresQueueRepository) ListEvents(ctx context.Context, tenantID, itemID string, limit, offset int) ([]*domain.QueueEvent, error) {
	query := fmt.Sprintf(`
		SELECT %s
		FROM moderation_queue_events
		WHERE tenant_id = $1 AND item_id = $2
		ORDER BY occurred_at ASC, id ASC
		LIMIT $3 OFFSET $4`, queueEventColumns)
	rows, err := r.db.Query(ctx, query, tenantID, itemID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []*domain.QueueEvent
	for rows.Next() {
		event, err := scanQueueEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

type PostgresTenantAccessRepository struct {
	db *pgxpool.Pool
}

func NewPostgresTenantAccessRepository(db *pgxpool.Pool) *PostgresTenantAccessRepository {
	return &PostgresTenantAccessRepository{db: db}
}

func (r *PostgresTenantAccessRepository) GetRole(ctx context.Context, tenantID, userID string) (string, error) {
	var role string
	err := r.db.QueryRow(ctx, `
		SELECT role
		FROM tenant_members
		WHERE tenant_id = $1 AND user_id = $2`, tenantID, userID).Scan(&role)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", domain.ErrPermissionDenied
		}
		return "", err
	}
	return role, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanQueueItem(row scanner) (*domain.ModerationQueueItem, error) {
	var (
		sessionID            sql.NullString
		sourceID             sql.NullString
		externalEventID      sql.NullString
		idempotencyKey       sql.NullString
		subjectID            sql.NullString
		authorID             sql.NullString
		authorUsername       sql.NullString
		contentLanguage      sql.NullString
		riskScore            sql.NullFloat64
		policyReason         sql.NullString
		reviewerID           sql.NullString
		decisionReason       sql.NullString
		dueAt                sql.NullTime
		reviewedAt           sql.NullTime
		createdBy            sql.NullString
		updatedBy            sql.NullString
		deletedBy            sql.NullString
		deletedAt            sql.NullTime
		sourceType           string
		subjectType          string
		severity             string
		status               string
		categoriesJSON       []byte
		decisionMetadataJSON []byte
		metadataJSON         []byte
	)

	item := &domain.ModerationQueueItem{}
	err := row.Scan(
		&item.ID,
		&item.TenantID,
		&sessionID,
		&item.Platform,
		&sourceType,
		&sourceID,
		&externalEventID,
		&idempotencyKey,
		&subjectType,
		&subjectID,
		&authorID,
		&authorUsername,
		&item.ContentText,
		&contentLanguage,
		&item.ContentHash,
		&categoriesJSON,
		&severity,
		&item.Priority,
		&status,
		&riskScore,
		&policyReason,
		&reviewerID,
		&decisionReason,
		&decisionMetadataJSON,
		&metadataJSON,
		&dueAt,
		&reviewedAt,
		&createdBy,
		&updatedBy,
		&deletedBy,
		&item.CreatedAt,
		&item.UpdatedAt,
		&deletedAt,
	)
	if err != nil {
		return nil, err
	}

	item.SessionID = sessionID.String
	item.SourceType = domain.QueueSourceType(sourceType)
	item.SourceID = sourceID.String
	item.ExternalEventID = externalEventID.String
	item.IdempotencyKey = idempotencyKey.String
	item.SubjectType = domain.QueueSubjectType(subjectType)
	item.SubjectID = subjectID.String
	item.AuthorID = authorID.String
	item.AuthorUsername = authorUsername.String
	item.ContentLanguage = contentLanguage.String
	item.Severity = domain.QueueSeverity(severity)
	item.Status = domain.QueueStatus(status)
	if riskScore.Valid {
		value := riskScore.Float64
		item.RiskScore = &value
	}
	item.PolicyReason = policyReason.String
	item.ReviewerID = reviewerID.String
	item.DecisionReason = decisionReason.String
	item.DueAt = nullTimePtr(dueAt)
	item.ReviewedAt = nullTimePtr(reviewedAt)
	item.CreatedBy = createdBy.String
	item.UpdatedBy = updatedBy.String
	item.DeletedBy = deletedBy.String
	item.DeletedAt = nullTimePtr(deletedAt)
	if len(categoriesJSON) > 0 {
		if err := json.Unmarshal(categoriesJSON, &item.Categories); err != nil {
			return nil, err
		}
	}
	if len(decisionMetadataJSON) > 0 {
		if err := json.Unmarshal(decisionMetadataJSON, &item.DecisionMetadata); err != nil {
			return nil, err
		}
	}
	if len(metadataJSON) > 0 {
		if err := json.Unmarshal(metadataJSON, &item.Metadata); err != nil {
			return nil, err
		}
	}
	return item, nil
}

func scanQueueEvent(row scanner) (*domain.QueueEvent, error) {
	var (
		eventType    string
		fromStatus   sql.NullString
		toStatus     sql.NullString
		actorID      sql.NullString
		reason       sql.NullString
		metadataJSON []byte
	)

	event := &domain.QueueEvent{}
	err := row.Scan(
		&event.ID,
		&event.TenantID,
		&event.ItemID,
		&eventType,
		&fromStatus,
		&toStatus,
		&actorID,
		&reason,
		&metadataJSON,
		&event.OccurredAt,
	)
	if err != nil {
		return nil, err
	}
	event.EventType = domain.QueueEventType(eventType)
	event.FromStatus = domain.QueueStatus(fromStatus.String)
	event.ToStatus = domain.QueueStatus(toStatus.String)
	event.ActorID = actorID.String
	event.Reason = reason.String
	if len(metadataJSON) > 0 {
		if err := json.Unmarshal(metadataJSON, &event.Metadata); err != nil {
			return nil, err
		}
	}
	return event, nil
}

func insertEvent(ctx context.Context, tx pgx.Tx, event *domain.QueueEvent) error {
	if event == nil {
		return nil
	}
	metadataJSON, err := marshalObject(event.Metadata)
	if err != nil {
		return err
	}
	query := `
		INSERT INTO moderation_queue_events (
			id, tenant_id, item_id, event_type, from_status, to_status,
			actor_id, reason, metadata, occurred_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`
	_, err = tx.Exec(ctx, query,
		event.ID,
		event.TenantID,
		event.ItemID,
		event.EventType,
		nullableQueueStatus(event.FromStatus),
		nullableQueueStatus(event.ToStatus),
		nullableString(event.ActorID),
		nullableString(event.Reason),
		metadataJSON,
		event.OccurredAt,
	)
	return err
}

func marshalObject(metadata map[string]any) ([]byte, error) {
	if metadata == nil {
		metadata = map[string]any{}
	}
	return json.Marshal(metadata)
}

func nonNilStringSlice(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func nullableString(value string) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return value
}

func nullableFloat(value *float64) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableTime(value *time.Time) any {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC()
}

func nullableQueueStatus(value domain.QueueStatus) any {
	if value == "" {
		return nil
	}
	return value
}

func nullTimePtr(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	normalized := value.Time.UTC()
	return &normalized
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
