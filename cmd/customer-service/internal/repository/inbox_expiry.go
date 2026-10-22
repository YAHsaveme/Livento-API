package repository

import "context"

// ReconcileInboxConnections reads saved connection facts only; it never refreshes
// a token or contacts Facebook. Both resolve and insert batches are bounded to100.
func (r *PostgresRepository) ReconcileInboxConnections(ctx context.Context, cursor string) (string, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `WITH stale AS (
  SELECT n.id FROM notification_inbox n WHERE n.kind IN ('facebook_expiring','facebook_expired') AND n.resolved_at IS NULL
  AND (NOT EXISTS(SELECT 1 FROM tenant_members m JOIN users u ON u.id=m.user_id WHERE m.tenant_id=n.tenant_id AND m.user_id=n.recipient_user_id AND m.role IN ('owner','admin') AND u.is_active)
   OR NOT EXISTS(SELECT 1 FROM platform_connections c WHERE c.tenant_id=n.tenant_id AND c.id=n.resource_id
    AND c.platform='facebook' AND c.disconnected_at IS NULL AND c.status IN ('active','expired')
    AND c.token_expires_at IS NOT DISTINCT FROM n.source_expiry
    AND ((n.kind='facebook_expiring' AND c.status='active' AND c.token_expires_at>CURRENT_TIMESTAMP AND c.token_expires_at<=CURRENT_TIMESTAMP+interval '7 days')
      OR(n.kind='facebook_expired' AND (c.status='expired' OR c.token_expires_at<=CURRENT_TIMESTAMP)))))
  ORDER BY n.id LIMIT 100 FOR UPDATE OF n SKIP LOCKED
 ) UPDATE notification_inbox n SET resolved_at=CURRENT_TIMESTAMP FROM stale s WHERE n.id=s.id`)
	if err != nil {
		return "", err
	}
	var after any
	if cursor != "" {
		after = cursor
	}
	var last *string
	var inserted int64
	err = tx.QueryRow(ctx, `WITH candidates AS (
  SELECT c.id,c.tenant_id,c.token_expires_at,
   COALESCE(NULLIF(left(regexp_replace(c.account_name,'[[:cntrl:]]','','g'),200),''),'Kết nối Facebook') AS label,
   CASE WHEN c.status='expired' OR c.token_expires_at<=CURRENT_TIMESTAMP THEN 'facebook_expired' ELSE 'facebook_expiring' END AS kind
  FROM platform_connections c WHERE c.platform='facebook' AND c.status IN ('active','expired') AND c.disconnected_at IS NULL
   AND (c.status='expired' OR c.token_expires_at<=CURRENT_TIMESTAMP+interval '7 days') AND ($1::uuid IS NULL OR c.id>$1)
  ORDER BY c.id LIMIT 100
 ), recorded AS (
  INSERT INTO notification_inbox(tenant_id,recipient_user_id,kind,source_key,resource_id,context_label,source_expiry)
  SELECT c.tenant_id,m.user_id,c.kind,encode(sha256(convert_to(c.kind||':'||c.id::text||':'||COALESCE(extract(epoch from c.token_expires_at)::text,'unknown'),'UTF8')),'hex'),c.id,c.label,c.token_expires_at
  FROM candidates c JOIN tenant_members m ON m.tenant_id=c.tenant_id JOIN users u ON u.id=m.user_id
  WHERE m.role IN ('owner','admin') AND u.is_active
  ON CONFLICT(tenant_id,recipient_user_id,source_key) DO UPDATE
  SET resolved_at=NULL,read_at=NULL,created_at=CURRENT_TIMESTAMP,expires_at=CURRENT_TIMESTAMP+interval '90 days',context_label=EXCLUDED.context_label
  WHERE notification_inbox.resolved_at IS NOT NULL RETURNING id
 ) SELECT (SELECT id::text FROM candidates ORDER BY id DESC LIMIT 1),(SELECT count(*) FROM recorded)`, after).Scan(&last, &inserted)
	if err != nil {
		return "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return "", err
	}
	if last == nil {
		return "", nil
	}
	return *last, nil
}
