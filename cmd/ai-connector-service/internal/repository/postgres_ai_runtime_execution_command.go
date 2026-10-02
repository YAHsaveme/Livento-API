package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

const executionCommandColumns = `tenant_id::text, stream_session_id::text, runtime_session_id, generation,
	command_id, command, actor_id, requested_at, outcome, runtime_replayed, replay_count`

func scanExecutionCommand(row pgx.Row) (*domain.AIRuntimeExecutionCommandRecord, error) {
	var record domain.AIRuntimeExecutionCommandRecord
	var outcome []byte
	var command string
	req := &record.Request
	if err := row.Scan(&req.TenantID, &req.BusinessSessionID, &req.RuntimeSessionID, &req.Generation,
		&req.CommandID, &command, &req.ActorID, &req.RequestedAt, &outcome, &record.RuntimeReplayed, &record.ReplayCount); err != nil {
		return nil, err
	}
	req.Command, req.RequestedAt = executioncontract.Command(command), req.RequestedAt.UTC()
	if outcome != nil {
		record.Outcome = &executioncontract.CommandOutcome{}
		if err := json.Unmarshal(outcome, record.Outcome); err != nil {
			return nil, fmt.Errorf("decode execution command outcome: %w", err)
		}
	}
	return &record, nil
}

func (r *postgresAIRuntimeControlRepository) ClaimExecutionCommand(ctx context.Context, req executioncontract.CommandRequest) (*domain.AIRuntimeExecutionCommandRecord, error) {
	if _, err := r.db.Exec(ctx, `
		INSERT INTO ai_runtime_execution_commands
			(tenant_id, stream_session_id, generation, runtime_session_id, command_id, command, actor_id, requested_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (tenant_id, stream_session_id, generation, command_id) DO NOTHING`,
		req.TenantID, req.BusinessSessionID, req.Generation, req.RuntimeSessionID,
		req.CommandID, string(req.Command), req.ActorID, req.RequestedAt); err != nil {
		return nil, fmt.Errorf("claim execution command: %w", err)
	}
	return r.getExecutionCommand(ctx, req.Identity, req.CommandID)
}

func (r *postgresAIRuntimeControlRepository) getExecutionCommand(ctx context.Context, id executioncontract.Identity, commandID string) (*domain.AIRuntimeExecutionCommandRecord, error) {
	record, err := scanExecutionCommand(r.db.QueryRow(ctx, `SELECT `+executionCommandColumns+`
		FROM ai_runtime_execution_commands
		WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 AND command_id = $4`,
		id.TenantID, id.BusinessSessionID, id.Generation, commandID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrAIRuntimeSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get execution command: %w", err)
	}
	return record, nil
}

func (r *postgresAIRuntimeControlRepository) RecordExecutionCommandOutcome(ctx context.Context, outcome executioncontract.CommandOutcome, runtimeReplayed bool) (*domain.AIRuntimeExecutionCommandRecord, error) {
	raw, err := json.Marshal(outcome)
	if err != nil {
		return nil, fmt.Errorf("encode execution command outcome: %w", err)
	}
	var effect, reason *string
	if outcome.Effect != "" {
		effect = &outcome.Effect
	}
	if outcome.ReasonCode != "" {
		value := string(outcome.ReasonCode)
		reason = &value
	}
	var sequence *int64
	if outcome.Sequence > 0 {
		value := int64(outcome.Sequence)
		sequence = &value
	}
	// Only a pending row is filled; a recorded outcome is immutable.
	if _, err := r.db.Exec(ctx, `
		UPDATE ai_runtime_execution_commands
		SET status = $5, reason_code = $6, effect = $7, held = $8, sequence = $9,
		    outcome = $10::jsonb, runtime_replayed = $11, result_at = $12
		WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 AND command_id = $4
		  AND status IS NULL`,
		outcome.TenantID, outcome.BusinessSessionID, outcome.Generation, outcome.CommandID,
		outcome.Status, reason, effect, outcome.Held, sequence, raw, runtimeReplayed, outcome.ResultAt); err != nil {
		return nil, fmt.Errorf("record execution command outcome: %w", err)
	}
	return r.getExecutionCommand(ctx, outcome.Identity, outcome.CommandID)
}

func (r *postgresAIRuntimeControlRepository) MarkExecutionCommandReplayed(ctx context.Context, id executioncontract.Identity, commandID string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE ai_runtime_execution_commands SET replay_count = replay_count + 1
		WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3 AND command_id = $4`,
		id.TenantID, id.BusinessSessionID, id.Generation, commandID)
	if err != nil {
		return fmt.Errorf("mark execution command replayed: %w", err)
	}
	return nil
}

func (r *postgresAIRuntimeControlRepository) FindAppliedTerminalCommand(ctx context.Context, id executioncontract.Identity) (*domain.AIRuntimeExecutionCommandRecord, error) {
	record, err := scanExecutionCommand(r.db.QueryRow(ctx, `SELECT `+executionCommandColumns+`
		FROM ai_runtime_execution_commands
		WHERE tenant_id = $1 AND stream_session_id = $2 AND generation = $3
		  AND status = 'applied' AND command IN ('end', 'emergency_end')
		ORDER BY result_at DESC LIMIT 1`,
		id.TenantID, id.BusinessSessionID, id.Generation))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find applied terminal command: %w", err)
	}
	return record, nil
}
