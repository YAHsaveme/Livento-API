package repository

import (
	"context"
	"fmt"
)

// Atomic reservation before any Runtime request. Recreating a script set cannot
// reset the counter; tenant/session scope is checked in the same database write.
func (r *postgresAIRuntimeControlRepository) ReserveMerchantGeneration(ctx context.Context, tenantID, sessionID, setID, previousBatchID, requestKey string, limit, targetSeconds int) (bool, error) {
	if limit < 1 || requestKey == "" || targetSeconds < 60 || targetSeconds > 1200 {
		return false, fmt.Errorf("invalid generation budget")
	}
	tag, err := r.db.Exec(ctx, `
 UPDATE ai_runtime_sessions
 SET metadata = metadata || jsonb_build_object('merchant_generation_budget',
   jsonb_build_object('request_key', $5::text, 'target_seconds',
     CASE WHEN metadata #>> '{merchant_generation_budget,request_key}' = $5::text
       THEN COALESCE((metadata #>> '{merchant_generation_budget,target_seconds}')::int,$7::int)
       ELSE $7::int END, 'used',
     COALESCE((metadata #>> '{merchant_generation_budget,used}')::int, 0)
       + CASE WHEN metadata #>> '{merchant_generation_budget,request_key}' = $5::text THEN 0 ELSE 1 END))
 WHERE tenant_id = $1 AND stream_session_id = $2
   AND metadata #>> '{merchant_preparation,script_set_id}' = $3::text
   AND (CASE WHEN metadata #>> '{merchant_generation,script_set_id}' = $3::text
             THEN metadata #>> '{merchant_generation,batch_id}' END)
       IS NOT DISTINCT FROM NULLIF($4::text, '')
   AND (metadata #>> '{merchant_generation_budget,request_key}' = $5::text
        OR COALESCE((metadata #>> '{merchant_generation_budget,used}')::int, 0) < $6)`,
		tenantID, sessionID, setID, previousBatchID, requestKey, limit, targetSeconds)
	if err != nil {
		return false, fmt.Errorf("reserve generation budget: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
