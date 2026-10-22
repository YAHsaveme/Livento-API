package repository

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type postgresSessionCostRepo struct{ db *pgxpool.Pool }

func NewPostgresSessionCostRepository(db *pgxpool.Pool) domain.SessionCostStore {
	return &postgresSessionCostRepo{db: db}
}

// The single INSERT ... SELECT is the identity check: a row is written only when the business session belongs to the
// tenant AND the runtime session row carries the same tenant, business session, runtime session id and execution
// generation. Nothing the producer says is trusted on its own.
const insertSessionCostSQL = `
INSERT INTO session_cost_events (
	tenant_id, stream_session_id, runtime_session_id, generation, event_id, cost_kind, cost_key,
	provider, model, usage_source, input_tokens, output_tokens, characters, audio_ms, seconds, occurred_at, content_hash)
SELECT s.tenant_id, s.id, r.runtime_session_id, r.metadata->>'execution_generation', $5::text, $6::text, $7::text,
	$8::text, $9::text, $10::text, $11::bigint, $12::bigint, $13::bigint, $14::bigint, $15::numeric(12,3), $16::timestamptz, $17::text
FROM stream_sessions s
JOIN ai_runtime_sessions r ON r.tenant_id = s.tenant_id AND r.stream_session_id = s.id
WHERE s.tenant_id = $1::uuid AND s.id = $2::uuid
	AND r.tenant_id = $1::uuid AND r.stream_session_id = $2::uuid
	AND r.runtime_session_id = $3 AND r.metadata->>'execution_generation' = $4
ON CONFLICT DO NOTHING`

const existingSessionCostSQL = `
SELECT event_id, stream_session_id::text, runtime_session_id, generation, cost_kind, cost_key, content_hash
FROM session_cost_events
WHERE tenant_id = $1::uuid AND (event_id = $2 OR (stream_session_id = $3::uuid AND runtime_session_id = $4 AND generation = $5 AND cost_kind = $6 AND cost_key = $7))`

func (r *postgresSessionCostRepo) IngestSessionCost(ctx context.Context, e domain.SessionCostEvent) (domain.SessionCostOutcome, error) {
	tag, err := r.db.Exec(ctx, insertSessionCostSQL, e.TenantID, e.StreamID, e.RuntimeSessionID, e.Generation,
		e.EventID, e.CostKind, e.CostKey, e.Provider, e.Model, e.UsageSource,
		e.InputTokens, e.OutputTokens, e.Characters, e.AudioMS, e.Seconds, e.OccurredAt, e.ContentHash)
	if err != nil {
		return "", fmt.Errorf("insert session cost event: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return domain.SessionCostInserted, nil
	}
	// Nothing was written: either a replay/conflict (a row exists) or the identity did not match (no row).
	rows, err := r.db.Query(ctx, existingSessionCostSQL, e.TenantID, e.EventID, e.StreamID, e.RuntimeSessionID, e.Generation, e.CostKind, e.CostKey)
	if err != nil {
		return "", fmt.Errorf("read existing session cost event: %w", err)
	}
	defer rows.Close()
	found := 0
	for rows.Next() {
		var eventID, stream, runtime, generation, kind, key, hash string
		if err := rows.Scan(&eventID, &stream, &runtime, &generation, &kind, &key, &hash); err != nil {
			return "", err
		}
		found++
		// A replay is the same semantic key with the same content; a fresh envelope id does not make it new.
		same := stream == e.StreamID && runtime == e.RuntimeSessionID && generation == e.Generation &&
			kind == e.CostKind && key == e.CostKey && hash == e.ContentHash
		if !same {
			return "", fmt.Errorf("%w: key or event id already holds different content", domain.ErrSessionCostConflict)
		}
	}
	if err := rows.Err(); err != nil && err != pgx.ErrNoRows {
		return "", err
	}
	if found == 0 {
		return "", fmt.Errorf("%w: identity does not match a runtime session of this tenant", domain.ErrSessionCostRejected)
	}
	return domain.SessionCostDuplicate, nil
}
