package repository

import "context"

func (r *postgresAIRuntimeControlRepository) ReserveMerchantPartGeneration(ctx context.Context, tenantID, sessionID, setID, key string, limit int) (bool, error) {
	if limit < 1 || limit > 100 || key == "" {
		return false, nil
	}
	tag, err := r.db.Exec(ctx, `UPDATE ai_runtime_sessions SET metadata = metadata ||
 jsonb_build_object('merchant_part_generation_budget',jsonb_build_object(
  'used',COALESCE((metadata #>> '{merchant_part_generation_budget,used}')::int,0)
    + CASE WHEN COALESCE(metadata #> '{merchant_part_generation_budget,keys}','{}'::jsonb) ? $4::text THEN 0 ELSE 1 END,
  'keys',COALESCE(metadata #> '{merchant_part_generation_budget,keys}','{}'::jsonb) || jsonb_build_object($4::text,true)))
 WHERE tenant_id=$1 AND stream_session_id=$2 AND metadata #>> '{merchant_preparation,script_set_id}'=$3::text
 AND (COALESCE(metadata #> '{merchant_part_generation_budget,keys}','{}'::jsonb) ? $4::text
      OR COALESCE((metadata #>> '{merchant_part_generation_budget,used}')::int,0)<$5)`, tenantID, sessionID, setID, key, limit)
	return tag.RowsAffected() == 1, err
}
