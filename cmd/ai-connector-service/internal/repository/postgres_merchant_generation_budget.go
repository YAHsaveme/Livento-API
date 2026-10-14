package repository

import (
	"context"
	"fmt"
)

// Atomic reservation before any Runtime request. Recreating a script set cannot
// reset the counter; tenant/session scope is checked in the same database write.
func (r *postgresAIRuntimeControlRepository) ReserveMerchantGeneration(ctx context.Context, tenantID, sessionID, setID, previousBatchID, requestKey string, limit int) (bool, error) {
	if limit < 1 || requestKey == "" {
		return false, fmt.Errorf("invalid generation budget")
	}
	tag, err := r.db.Exec(ctx, `
 UPDATE ai_runtime_sessions
 SET metadata = metadata || jsonb_build_object('merchant_generation_budget',
   jsonb_build_object('request_key', $5::text, 'used',
     COALESCE((metadata #>> '{merchant_generation_budget,used}')::int, 0)
       + CASE WHEN metadata #>> '{merchant_generation_budget,request_key}' = $5::text THEN 0 ELSE 1 END))
 WHERE tenant_id = $1 AND stream_session_id = $2
   AND metadata #>> '{merchant_preparation,script_set_id}' = $3::text
   AND (CASE WHEN metadata #>> '{merchant_generation,script_set_id}' = $3::text
             THEN metadata #>> '{merchant_generation,batch_id}' END)
       IS NOT DISTINCT FROM NULLIF($4::text, '')
   AND (metadata #>> '{merchant_generation_budget,request_key}' = $5::text
        OR COALESCE((metadata #>> '{merchant_generation_budget,used}')::int, 0) < $6)`,
		tenantID, sessionID, setID, previousBatchID, requestKey, limit)
	if err != nil {
		return false, fmt.Errorf("reserve generation budget: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
