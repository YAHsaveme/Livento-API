package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

const chatEventColumns = `
	id, tenant_id, session_id, platform, external_message_id,
	user_id, username, display_name, avatar_url, message, message_type,
	language, sentiment, priority, is_vip, is_moderator, gift_name,
	gift_value, product_id, metadata, occurred_at, created_by, created_at`

type postgresChatSimulatorRepo struct {
	db *pgxpool.Pool
}

func NewPostgresChatSimulatorRepository(db *pgxpool.Pool) domain.ChatEventRepository {
	return &postgresChatSimulatorRepo{db: db}
}

func (r *postgresChatSimulatorRepo) CreateChatEvent(ctx context.Context, event *domain.SimulatedChatMessage) error {
	metadataJSON, err := marshalMetadata(event.Metadata)
	if err != nil {
		return err
	}
	if event.CreatedAt.IsZero() {
		event.CreatedAt = time.Now().UTC()
	}

	query := `
		INSERT INTO stream_chat_events (
			id, tenant_id, session_id, platform, external_message_id,
			user_id, username, display_name, avatar_url, message, message_type,
			language, sentiment, priority, is_vip, is_moderator, gift_name,
			gift_value, product_id, metadata, occurred_at, created_by, created_at
		)
		VALUES (
			$1, $2, $3, $4, $5,
			$6, $7, $8, $9, $10, $11,
			$12, $13, $14, $15, $16, $17,
			$18, $19, $20, $21, $22, $23
		)
		ON CONFLICT (tenant_id, session_id, external_message_id)
			WHERE external_message_id IS NOT NULL
		DO NOTHING`

	_, err = r.db.Exec(ctx, query,
		event.ID,
		event.TenantID,
		event.SessionID,
		event.Platform,
		nullableString(event.ExternalMessageID),
		event.UserID,
		event.Username,
		nullableString(event.DisplayName),
		nullableString(event.AvatarURL),
		event.Message,
		event.MessageType,
		nullableString(event.Language),
		event.Sentiment,
		event.Priority,
		event.IsVIP,
		event.IsModerator,
		nullableString(event.GiftName),
		nullableIntValue(event.GiftValue),
		nullableString(event.ProductID),
		metadataJSON,
		event.OccurredAt.UTC(),
		nullableString(event.CreatedBy),
		event.CreatedAt.UTC(),
	)
	return err
}

func (r *postgresChatSimulatorRepo) ListChatEvents(ctx context.Context, filter domain.ChatEventFilter) ([]*domain.SimulatedChatMessage, error) {
	if filter.Limit <= 0 {
		filter.Limit = 50
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}

	query := `
		SELECT ` + chatEventColumns + `
		FROM stream_chat_events
		WHERE tenant_id = $1 AND session_id = $2
		ORDER BY occurred_at DESC, created_at DESC, id DESC
		LIMIT $3 OFFSET $4`

	rows, err := r.db.Query(ctx, query, filter.TenantID, filter.SessionID, filter.Limit, filter.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []*domain.SimulatedChatMessage
	for rows.Next() {
		event, err := scanChatEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

type chatScanner interface {
	Scan(dest ...any) error
}

func scanChatEvent(row chatScanner) (*domain.SimulatedChatMessage, error) {
	var (
		externalMessageID sql.NullString
		displayName       sql.NullString
		avatarURL         sql.NullString
		language          sql.NullString
		giftName          sql.NullString
		giftValue         sql.NullInt32
		productID         sql.NullString
		createdBy         sql.NullString
		metadataJSON      []byte
		messageType       string
		sentiment         string
	)

	event := &domain.SimulatedChatMessage{}
	err := row.Scan(
		&event.ID,
		&event.TenantID,
		&event.SessionID,
		&event.Platform,
		&externalMessageID,
		&event.UserID,
		&event.Username,
		&displayName,
		&avatarURL,
		&event.Message,
		&messageType,
		&language,
		&sentiment,
		&event.Priority,
		&event.IsVIP,
		&event.IsModerator,
		&giftName,
		&giftValue,
		&productID,
		&metadataJSON,
		&event.OccurredAt,
		&createdBy,
		&event.CreatedAt,
	)
	if err != nil {
		return nil, err
	}

	event.ExternalMessageID = externalMessageID.String
	event.DisplayName = displayName.String
	event.AvatarURL = avatarURL.String
	event.MessageType = domain.ChatMessageType(messageType)
	event.Language = language.String
	event.Sentiment = domain.ChatSentiment(sentiment)
	event.GiftName = giftName.String
	if giftValue.Valid {
		event.GiftValue = int(giftValue.Int32)
	}
	event.ProductID = productID.String
	event.CreatedBy = createdBy.String
	if len(metadataJSON) > 0 {
		if err := json.Unmarshal(metadataJSON, &event.Metadata); err != nil {
			return nil, err
		}
	}
	return event, nil
}

func nullableIntValue(value int) any {
	if value <= 0 {
		return nil
	}
	return value
}
