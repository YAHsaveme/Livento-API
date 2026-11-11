package repository

import "context"

func (r *postgresAIRuntimeControlRepository) ReserveMerchantPartGeneration(ctx context.Context, tenantID, sessionID, setID, key string, limit int) (bool, error) {
	if limit < 1 || limit > 100 || key == "" {
		return false, nil
	}
	tag, err := r.db.Exec(ctx, `UPDATE ai_runtime_sessions SET metadata = metadata ||
 jsonb_build_object('merchant_part_generation_budget',COALESCE(metadata #> '{merchant_part_generation_budget}','{}'::jsonb) || jsonb_build_object(
  'used',COALESCE((metadata #>> '{merchant_part_generation_budget,used}')::int,0)
    + CASE WHEN COALESCE(metadata #> '{merchant_part_generation_budget,keys}','{}'::jsonb) ? $4::text THEN 0 ELSE 1 END,
  'keys',COALESCE(metadata #> '{merchant_part_generation_budget,keys}','{}'::jsonb) || jsonb_build_object($4::text,true)))
 WHERE tenant_id=$1 AND stream_session_id=$2 AND metadata #>> '{merchant_preparation,script_set_id}'=$3::text
 AND (COALESCE(metadata #> '{merchant_part_generation_budget,keys}','{}'::jsonb) ? $4::text
      OR COALESCE((metadata #>> '{merchant_part_generation_budget,used}')::int,0)<$5)`, tenantID, sessionID, setID, key, limit)
	return tag.RowsAffected() == 1, err
}

func (r *postgresAIRuntimeControlRepository) BindMerchantPartWorkflow(ctx context.Context, tenantID, sessionID, workflowID, key string) error {
	_, err := r.db.Exec(ctx, `UPDATE ai_runtime_sessions SET metadata = metadata ||
 jsonb_build_object('merchant_part_generation_budget', COALESCE(metadata #> '{merchant_part_generation_budget}','{}'::jsonb) ||
  jsonb_build_object('workflows', COALESCE(metadata #> '{merchant_part_generation_budget,workflows}','{}'::jsonb) || jsonb_build_object($3::text,$4::text)))
 WHERE tenant_id=$1 AND stream_session_id=$2 AND metadata #> '{merchant_part_generation_budget,keys}' ? $4::text`, tenantID, sessionID, workflowID, key)
	return err
}

// RefundMerchantPartGeneration is one conditional UPDATE: it only matches while
// the key is reserved and not yet refunded, so concurrent/repeated calls refund
// at most once, and used never goes below 0.
func (r *postgresAIRuntimeControlRepository) RefundMerchantPartGeneration(ctx context.Context, tenantID, sessionID, key string) (bool, error) {
	tag, err := r.db.Exec(ctx, `UPDATE ai_runtime_sessions SET metadata = metadata ||
 jsonb_build_object('merchant_part_generation_budget', (metadata #> '{merchant_part_generation_budget}') ||
  jsonb_build_object(
   'used', GREATEST(COALESCE((metadata #>> '{merchant_part_generation_budget,used}')::int,0)-1,0),
   'failed', COALESCE((metadata #>> '{merchant_part_generation_budget,failed}')::int,0)+1,
   'refunded', COALESCE(metadata #> '{merchant_part_generation_budget,refunded}','{}'::jsonb) || jsonb_build_object($3::text,true)))
 WHERE tenant_id=$1 AND stream_session_id=$2
 AND metadata #> '{merchant_part_generation_budget,keys}' ? $3::text
 AND NOT (COALESCE(metadata #> '{merchant_part_generation_budget,refunded}','{}'::jsonb) ? $3::text)`, tenantID, sessionID, key)
	return tag.RowsAffected() == 1, err
}
