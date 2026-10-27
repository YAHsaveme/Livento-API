package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// One global advisory lock serializes every avatar write. Writes are rare (10 per minute per operator), so this is enough
// to make the idempotency lookup, the "last active avatar" count and the update one atomic step.
const avatarCatalogLockKey int64 = 0x4156415441524c4b // "AVATARLK"

var (
	avatarInsertColumns = []string{"slug", "display_name", "gender", "language", "thumbnail_url", "kind", "provider_ref", "suggested_voice_id", "sample_line", "tier", "status", "sort_order", "min_plan_code", "owner_tenant_id"}
	avatarUpdateColumns = []string{"display_name", "gender", "language", "thumbnail_url", "kind", "provider_ref", "suggested_voice_id", "sample_line", "tier", "status", "sort_order", "min_plan_code"}
)

const avatarSelect = `id::text, slug, display_name, gender, language, thumbnail_url, kind, provider_ref, suggested_voice_id, sample_line, tier, status, sort_order, min_plan_code, created_at, updated_at, owner_tenant_id::text`

func scanAvatar(row pgx.Row) (avatarView, error) {
	var a avatarView
	err := row.Scan(&a.ID, &a.Slug, &a.DisplayName, &a.Gender, &a.Language, &a.ThumbnailURL, &a.Kind, &a.ProviderRef, &a.SuggestedVoiceID,
		&a.SampleLine, &a.Tier, &a.Status, &a.SortOrder, &a.MinPlanCode, &a.CreatedAt, &a.UpdatedAt, &a.OwnerTenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, &avatarErr{Status: 404, Code: "AVATAR_NOT_FOUND"}
	}
	return a, err
}

func (p *pgRepository) avatarPool() (*pgxpool.Pool, error) {
	if p.avatars == nil {
		return nil, errors.New("avatar administration unavailable")
	}
	return p.avatars, nil
}

func (p *pgRepository) ListAvatars(ctx context.Context, statuses []string) ([]avatarView, error) {
	pool, err := p.avatarPool()
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `SELECT `+avatarSelect+` FROM avatar_catalog WHERE status = ANY($1::text[]) ORDER BY (owner_tenant_id IS NOT NULL), sort_order, slug LIMIT 500`, statuses)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]avatarView, 0)
	for rows.Next() {
		a, err := scanAvatar(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (p *pgRepository) GetAvatar(ctx context.Context, id string) (avatarDetail, error) {
	pool, err := p.avatarPool()
	if err != nil {
		return avatarDetail{}, err
	}
	a, err := scanAvatar(pool.QueryRow(ctx, `SELECT `+avatarSelect+` FROM avatar_catalog WHERE id = $1::uuid`, id))
	if err != nil {
		return avatarDetail{}, err
	}
	rows, err := pool.Query(ctx, `SELECT id, action, operator, reason, created_at, before, after FROM avatar_catalog_history WHERE avatar_id = $1::uuid ORDER BY id DESC LIMIT 20`, id)
	if err != nil {
		return avatarDetail{}, err
	}
	defer rows.Close()
	history := make([]avatarHistoryEntry, 0)
	for rows.Next() {
		var e avatarHistoryEntry
		if err := rows.Scan(&e.ID, &e.Action, &e.Operator, &e.Reason, &e.CreatedAt, &e.Before, &e.After); err != nil {
			return avatarDetail{}, err
		}
		history = append(history, e)
	}
	return avatarDetail{Avatar: a, History: history}, rows.Err()
}

// ApplyAvatarWrite runs one write in ONE transaction: global lock, idempotency lookup, the change, the history row.
func (p *pgRepository) ApplyAvatarWrite(ctx context.Context, w avatarWrite) (avatarWriteResult, error) {
	pool, err := p.avatarPool()
	if err != nil {
		return avatarWriteResult{}, err
	}
	// Always READ COMMITTED, whatever the pooled connection's session default is (a DSN runtime parameter could set
	// repeatable read): the AV003/AV004 last-active guard is only sound under READ COMMITTED.
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return avatarWriteResult{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, avatarCatalogLockKey); err != nil {
		return avatarWriteResult{}, err
	}
	var prevOperator, prevHash string
	var prevStatus int
	var prevResult []byte
	err = tx.QueryRow(ctx, `SELECT operator, request_hash, result_status, result FROM avatar_catalog_history WHERE idempotency_key = $1::uuid`, w.Key).
		Scan(&prevOperator, &prevHash, &prevStatus, &prevResult)
	switch {
	case err == nil:
		// Same key and same request: the original answer, nothing written. Anything else is a misuse of the key.
		if prevOperator != w.Operator || prevHash != w.RequestHash {
			return avatarWriteResult{}, &avatarErr{Status: 409, Code: "IDEMPOTENCY_CONFLICT"}
		}
		return avatarWriteResult{Status: prevStatus, Result: prevResult, Replayed: true}, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return avatarWriteResult{}, err
	}

	var before *avatarView
	var after avatarView
	status := 200
	switch w.Op {
	case "create":
		status = 201
		after, err = p.createAvatarTx(ctx, tx, w)
	case "update":
		before, after, err = p.updateAvatarTx(ctx, tx, w)
	case "status":
		before, after, err = p.statusAvatarTx(ctx, tx, w)
	default:
		err = errors.New("unknown avatar operation")
	}
	if err != nil {
		return avatarWriteResult{}, mapAvatarDBError(err)
	}
	result, err := json.Marshal(map[string]any{"avatar": after})
	if err != nil {
		return avatarWriteResult{}, err
	}
	afterJSON, _ := json.Marshal(after)
	var beforeJSON any
	if before != nil {
		b, _ := json.Marshal(before)
		beforeJSON = b
	}
	if _, err := tx.Exec(ctx, `INSERT INTO avatar_catalog_history (avatar_id, operator, action, idempotency_key, request_hash, before, after, result_status, result, reason)
		VALUES ($1::uuid, $2, $3, $4::uuid, $5, $6::jsonb, $7::jsonb, $8, $9::jsonb, $10)`,
		after.ID, w.Operator, w.Op, w.Key, w.RequestHash, beforeJSON, afterJSON, status, result, w.Reason); err != nil {
		return avatarWriteResult{}, mapAvatarDBError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return avatarWriteResult{}, err
	}
	return avatarWriteResult{Status: status, Result: result}, nil
}

// FindAvatarWrite checks a stored idempotency answer before the handler spends its write budget. ApplyAvatarWrite
// repeats this check while holding the global lock, so concurrent first attempts still have exactly-once semantics.
func (p *pgRepository) FindAvatarWrite(ctx context.Context, w avatarWrite) (avatarWriteResult, bool, error) {
	pool, err := p.avatarPool()
	if err != nil {
		return avatarWriteResult{}, false, err
	}
	var prevOperator, prevHash string
	var prevStatus int
	var prevResult []byte
	err = pool.QueryRow(ctx, `SELECT operator, request_hash, result_status, result FROM avatar_catalog_history WHERE idempotency_key = $1::uuid`, w.Key).
		Scan(&prevOperator, &prevHash, &prevStatus, &prevResult)
	switch {
	case err == nil:
		if prevOperator != w.Operator || prevHash != w.RequestHash {
			return avatarWriteResult{}, false, &avatarErr{Status: 409, Code: "IDEMPOTENCY_CONFLICT"}
		}
		return avatarWriteResult{Status: prevStatus, Result: prevResult, Replayed: true}, true, nil
	case errors.Is(err, pgx.ErrNoRows):
		return avatarWriteResult{}, false, nil
	default:
		return avatarWriteResult{}, false, err
	}
}

// mapAvatarDBError turns the database's own refusals into business answers; anything else stays an outage.
func mapAvatarDBError(err error) error {
	var ae *avatarErr
	if errors.As(err, &ae) {
		return err
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch {
		case pg.Code == "AV001":
			return &avatarErr{Status: 409, Code: "AVATAR_REFERENCED_IMMUTABLE"}
		case pg.Code == "AV002":
			return &avatarErr{Status: 409, Code: "AVATAR_IMMUTABLE_FIELD"}
		case pg.Code == "AV003":
			return &avatarErr{Status: 409, Code: "AVATAR_LAST_ACTIVE"}
		case pg.Code == "AV004":
			return &avatarErr{Status: 409, Code: "AVATAR_READ_COMMITTED_REQUIRED"}
		case pg.Code == "23503" && pg.ConstraintName == "avatar_catalog_owner_tenant_id_fkey":
			return &avatarErr{Status: 400, Code: "AVATAR_OWNER_UNKNOWN", Fields: map[string]string{"owner_tenant_id": "AVATAR_OWNER_UNKNOWN"}}
		case pg.Code == "23505" && pg.ConstraintName == "avatar_catalog_slug_key":
			return &avatarErr{Status: 409, Code: "AVATAR_SLUG_TAKEN", Fields: map[string]string{"slug": "AVATAR_SLUG_TAKEN"}}
		case pg.Code == "23505" && pg.ConstraintName == "avatar_catalog_history_key_unique":
			return &avatarErr{Status: 409, Code: "IDEMPOTENCY_CONFLICT"}
		}
	}
	return err
}

func (p *pgRepository) planExists(ctx context.Context, tx pgx.Tx, f avatarFields) error {
	if f.MinPlanCode == nil {
		return nil
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM service_plans WHERE code = $1)`, *f.MinPlanCode).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return &avatarErr{Status: 400, Code: "AVATAR_PLAN_UNKNOWN", Fields: map[string]string{"min_plan_code": "AVATAR_PLAN_UNKNOWN"}}
	}
	return nil
}

func (p *pgRepository) createAvatarTx(ctx context.Context, tx pgx.Tx, w avatarWrite) (avatarView, error) {
	if err := p.planExists(ctx, tx, w.Fields); err != nil {
		return avatarView{}, err
	}
	f := w.Fields
	// A new avatar is always hidden: it becomes visible only through the status command, after it is checked.
	return scanAvatar(tx.QueryRow(ctx, `INSERT INTO avatar_catalog (`+strings.Join(avatarInsertColumns, ", ")+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'hidden', $11, $12, $13::uuid) RETURNING `+avatarSelect,
		w.Slug, f.DisplayName, f.Gender, f.Language, f.ThumbnailURL, f.Kind, f.ProviderRef, f.SuggestedVoiceID, f.SampleLine, f.Tier, f.SortOrder, f.MinPlanCode, w.Owner))
}

// loadForChange reads the platform avatar and refuses a stale expected_updated_at.
func loadForChange(ctx context.Context, tx pgx.Tx, id string, expected time.Time) (avatarView, error) {
	cur, err := scanAvatar(tx.QueryRow(ctx, `SELECT `+avatarSelect+` FROM avatar_catalog WHERE id = $1::uuid FOR UPDATE`, id))
	if err != nil {
		return cur, err
	}
	if !cur.UpdatedAt.Equal(expected) {
		return cur, &avatarErr{Status: 409, Code: "AVATAR_CHANGED"}
	}
	return cur, nil
}

func (p *pgRepository) updateAvatarTx(ctx context.Context, tx pgx.Tx, w avatarWrite) (*avatarView, avatarView, error) {
	cur, err := loadForChange(ctx, tx, w.ID, w.Expected)
	if err != nil {
		return nil, avatarView{}, err
	}
	if w.Slug != "" && w.Slug != cur.Slug {
		return nil, avatarView{}, &avatarErr{Status: 409, Code: "AVATAR_IMMUTABLE_FIELD", Fields: map[string]string{"slug": "AVATAR_IMMUTABLE_FIELD"}}
	}
	f := w.Fields
	if cur.Status == "active" && f.ThumbnailURL == nil {
		return nil, avatarView{}, &avatarErr{Status: 400, Code: "AVATAR_INVALID", Fields: map[string]string{"thumbnail_url": "AVATAR_THUMBNAIL_REQUIRED_TO_ACTIVATE"}}
	}
	if err := p.planExists(ctx, tx, f); err != nil {
		return nil, avatarView{}, err
	}
	next, err := scanAvatar(tx.QueryRow(ctx, `UPDATE avatar_catalog SET display_name = $2, gender = $3, language = $4, thumbnail_url = $5, kind = $6, provider_ref = $7,
		suggested_voice_id = $8, sample_line = $9, tier = $10, sort_order = $11, min_plan_code = $12
		WHERE id = $1::uuid AND updated_at = $13 RETURNING `+avatarSelect,
		w.ID, f.DisplayName, f.Gender, f.Language, f.ThumbnailURL, f.Kind, f.ProviderRef, f.SuggestedVoiceID, f.SampleLine, f.Tier, f.SortOrder, f.MinPlanCode, w.Expected))
	var ae *avatarErr
	if errors.As(err, &ae) && ae.Code == "AVATAR_NOT_FOUND" {
		err = &avatarErr{Status: 409, Code: "AVATAR_CHANGED"}
	}
	return &cur, next, err
}

func (p *pgRepository) statusAvatarTx(ctx context.Context, tx pgx.Tx, w avatarWrite) (*avatarView, avatarView, error) {
	cur, err := loadForChange(ctx, tx, w.ID, w.Expected)
	if err != nil {
		return nil, avatarView{}, err
	}
	if cur.Status == w.Status {
		return nil, avatarView{}, &avatarErr{Status: 409, Code: "AVATAR_STATUS_UNCHANGED"}
	}
	if w.Status == "active" && (cur.ThumbnailURL == nil || strings.TrimSpace(cur.SampleLine) == "") {
		return nil, avatarView{}, &avatarErr{Status: 400, Code: "AVATAR_INVALID", Fields: map[string]string{"thumbnail_url": "AVATAR_THUMBNAIL_REQUIRED_TO_ACTIVATE"}}
	}
	if cur.Status == "active" && cur.OwnerTenantID == nil {
		// Never remove the last active platform avatar (the advisory lock makes this count and the update one step).
		var others int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM avatar_catalog WHERE status = 'active' AND owner_tenant_id IS NULL AND id <> $1::uuid`, w.ID).Scan(&others); err != nil {
			return nil, avatarView{}, err
		}
		if others == 0 {
			return nil, avatarView{}, &avatarErr{Status: 409, Code: "AVATAR_LAST_ACTIVE"}
		}
	}
	next, err := scanAvatar(tx.QueryRow(ctx, `UPDATE avatar_catalog SET status = $2 WHERE id = $1::uuid RETURNING `+avatarSelect, w.ID, w.Status))
	return &cur, next, err
}

// validateAvatarRole mirrors validateCommandsRole: the DSN must be a login that is a member of the dedicated group role and has
// exactly its column grants (INSERT and UPDATE by column, no id/owner/timestamps), no DELETE/TRUNCATE, no other table, no
// SECURITY DEFINER function it can execute and no ownership. Its login default must be READ COMMITTED: the
// last-active trigger rejects a status retirement under a snapshot isolation level.
func validateAvatarRole(ctx context.Context, p *pgxpool.Pool) error {
	var safe bool
	err := p.QueryRow(ctx, `WITH r AS (SELECT * FROM pg_roles WHERE rolname=current_user)
 SELECT NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)
 AND current_user=session_user
 AND COALESCE(r.rolconfig, ARRAY[]::text[]) @> ARRAY['default_transaction_isolation=read committed']
 AND NOT EXISTS (SELECT 1 FROM pg_db_role_setting s CROSS JOIN LATERAL unnest(s.setconfig) AS c(setting)
  WHERE s.setrole=r.oid AND s.setdatabase IN (0, (SELECT oid FROM pg_database WHERE datname=current_database()))
    AND c.setting LIKE 'default_transaction_isolation=%' AND c.setting<>'default_transaction_isolation=read committed')
 AND pg_has_role(current_user,'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),'USAGE')
 AND NOT EXISTS (SELECT 1 FROM pg_roles x WHERE x.oid<>r.oid
  AND x.rolname<>'platform_admin_avatars_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)
  AND pg_has_role(current_user,x.oid,'MEMBER'))
 AND NOT EXISTS (SELECT 1 FROM pg_namespace n WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'
  AND (has_schema_privilege(current_user,n.oid,'CREATE') OR n.nspowner=r.oid))
 AND NOT has_database_privilege(current_user,current_database(),'CREATE')
 AND has_table_privilege(current_user,'public.avatar_catalog','SELECT')
 AND has_table_privilege(current_user,'public.avatar_catalog_history','SELECT')
 AND has_table_privilege(current_user,'public.avatar_catalog_history','INSERT')
 AND has_sequence_privilege(current_user,'public.avatar_catalog_history_id_seq','USAGE')
 AND has_column_privilege(current_user,'public.service_plans','code','SELECT')
 -- avatar_catalog: exactly the granted columns for INSERT and for UPDATE, never table-wide.
 AND NOT has_table_privilege(current_user,'public.avatar_catalog','INSERT,UPDATE')
 AND NOT EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid='public.avatar_catalog'::regclass AND a.attnum>0 AND NOT a.attisdropped AND (
   has_column_privilege(current_user,a.attrelid,a.attnum,'INSERT') <> (a.attname = ANY($1::text[]))
   OR has_column_privilege(current_user,a.attrelid,a.attnum,'UPDATE') <> (a.attname = ANY($2::text[]))))
 -- service_plans: SELECT (code) and nothing else.
 AND NOT has_table_privilege(current_user,'public.service_plans','SELECT')
 AND NOT EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid='public.service_plans'::regclass AND a.attnum>0 AND NOT a.attisdropped
   AND a.attname<>'code' AND has_column_privilege(current_user,a.attrelid,a.attnum,'SELECT'))
 AND NOT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%' AND c.relkind IN ('r','v','m','p','f','S') AND (
   c.relowner=r.oid OR (c.relkind<>'S' AND has_table_privilege(current_user,c.oid,'DELETE,TRUNCATE,REFERENCES,TRIGGER'))
   OR (c.relkind<>'S' AND (n.nspname<>'public' OR c.relname NOT IN ('avatar_catalog','avatar_catalog_history','service_plans'))
       AND has_any_column_privilege(current_user,c.oid,'SELECT,INSERT,UPDATE'))
   OR (n.nspname='public' AND c.relname='avatar_catalog_history' AND has_any_column_privilege(current_user,c.oid,'UPDATE'))
   OR (n.nspname='public' AND c.relname='service_plans' AND has_any_column_privilege(current_user,c.oid,'INSERT,UPDATE'))
   OR (c.relkind='S' AND (n.nspname<>'public' OR c.relname<>'avatar_catalog_history_id_seq')
       AND has_sequence_privilege(current_user,c.oid,'USAGE,SELECT,UPDATE'))
   OR (c.relkind='S' AND n.nspname='public' AND c.relname='avatar_catalog_history_id_seq' AND has_sequence_privilege(current_user,c.oid,'SELECT,UPDATE'))))
 AND NOT EXISTS (SELECT 1 FROM pg_proc f JOIN pg_namespace n ON n.oid=f.pronamespace
  WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%' AND (f.proowner=r.oid OR (f.prosecdef AND has_function_privilege(current_user,f.oid,'EXECUTE')))) FROM r`,
		avatarInsertColumns, avatarUpdateColumns).Scan(&safe)
	if err != nil || !safe {
		return errors.New("unsafe avatar administration role")
	}
	return nil
}
