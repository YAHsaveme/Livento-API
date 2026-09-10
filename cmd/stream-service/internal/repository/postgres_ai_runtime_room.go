package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// PostgresAIRuntimeRoomResolver is a read-only cross-service projection. The
// ai-connector service owns ai_runtime_sessions; stream-service only resolves
// the provider room needed for LiveKit token/egress/emergency-stop operations.
type PostgresAIRuntimeRoomResolver struct {
	db *pgxpool.Pool
}

func NewPostgresAIRuntimeRoomResolver(db *pgxpool.Pool) *PostgresAIRuntimeRoomResolver {
	return &PostgresAIRuntimeRoomResolver{db: db}
}

func (r *PostgresAIRuntimeRoomResolver) ResolveRoomName(ctx context.Context, tenantID, streamSessionID string) (string, error) {
	var roomName string
	err := r.db.QueryRow(ctx, `
		SELECT runtime_session_id
		FROM ai_runtime_sessions
		WHERE tenant_id = $1
		  AND stream_session_id = $2
		  AND status IN ('active', 'stopping')
		  AND runtime_session_id IS NOT NULL
	`, strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID)).Scan(&roomName)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrAIRuntimeRoomNotFound
	}
	if err != nil {
		return "", fmt.Errorf("resolve AI runtime media room: %w", err)
	}
	if strings.TrimSpace(roomName) == "" {
		return "", domain.ErrAIRuntimeRoomNotFound
	}
	return strings.TrimSpace(roomName), nil
}
