package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// ReadExecutionCommand is the read-only audit lookup by full identity and
// command id (P0-FB-021 A2): no claim, no outcome write, no replay mark.
// A missing row is (nil, nil).
func (r *postgresAIRuntimeControlRepository) ReadExecutionCommand(ctx context.Context, id executioncontract.Identity, commandID string) (*domain.AIRuntimeExecutionCommandRecord, error) {
	record, err := scanExecutionCommand(r.db.QueryRow(ctx, `SELECT `+executionCommandColumns+`
		FROM ai_runtime_execution_commands
		WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 AND command_id = $4
		  AND runtime_session_id = $5`,
		id.TenantID, id.BusinessSessionID, id.Generation, commandID, id.RuntimeSessionID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read execution command: %w", err)
	}
	return record, nil
}
