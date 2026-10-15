package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/pkg/authoringpolicy"
	"io"
	"net/http"
)

type settingsRepository interface {
	AuthoringPolicy(context.Context) (authoringpolicy.Policy, error)
	UpdateAuthoringPolicy(context.Context, authoringpolicy.Policy, string) (authoringpolicy.Policy, error)
}

func validateSettingsRole(ctx context.Context, p *pgxpool.Pool) error {
	var safe bool
	err := p.QueryRow(ctx, `WITH r AS (SELECT * FROM pg_roles WHERE rolname=current_user)
 SELECT NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)
 AND current_user=session_user
 AND pg_has_role(current_user,'platform_admin_settings_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),'USAGE')
 AND NOT EXISTS (SELECT 1 FROM pg_roles x WHERE x.oid<>r.oid
  AND x.rolname<>'platform_admin_settings_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)
  AND pg_has_role(current_user,x.oid,'MEMBER'))
 AND NOT has_schema_privilege(current_user,'public','CREATE')
 AND NOT has_database_privilege(current_user,current_database(),'CREATE')
 AND has_table_privilege(current_user,'platform_authoring_policy','SELECT')
 AND has_table_privilege(current_user,'platform_authoring_policy','UPDATE')
 AND has_table_privilege(current_user,'platform_authoring_policy_history','INSERT')
 AND NOT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname='public' AND c.relkind IN ('r','v','m','p','f','S') AND (
   c.relowner=r.oid OR has_table_privilege(current_user,c.oid,'DELETE,TRUNCATE,REFERENCES,TRIGGER')
   OR (c.relname<>'platform_authoring_policy' AND has_any_column_privilege(current_user,c.oid,'SELECT,UPDATE'))
   OR (c.relname<>'platform_authoring_policy_history' AND has_any_column_privilege(current_user,c.oid,'INSERT'))))
 AND NOT EXISTS (SELECT 1 FROM pg_proc f JOIN pg_namespace n ON n.oid=f.pronamespace
  WHERE n.nspname='public' AND f.prosecdef AND has_function_privilege(current_user,f.oid,'EXECUTE')) FROM r`).Scan(&safe)
	if err != nil || !safe {
		return errors.New("unsafe authoring settings role")
	}
	return nil
}

func (p *pgRepository) AuthoringPolicy(ctx context.Context) (authoringpolicy.Policy, error) {
	var policy authoringpolicy.Policy
	if p.settings == nil {
		return policy, errors.New("settings unavailable")
	}
	err := p.settings.QueryRow(ctx, `SELECT version,target_seconds,full_runs,part_runs FROM platform_authoring_policy WHERE singleton`).Scan(&policy.Version, &policy.TargetSeconds, &policy.FullRuns, &policy.PartRuns)
	return policy, err
}

var errSettingsConflict = errors.New("settings conflict")

func (p *pgRepository) UpdateAuthoringPolicy(ctx context.Context, next authoringpolicy.Policy, subject string) (authoringpolicy.Policy, error) {
	if p.settings == nil {
		return next, errors.New("settings unavailable")
	}
	tx, err := p.settings.Begin(ctx)
	if err != nil {
		return next, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE platform_authoring_policy SET version=version+1,target_seconds=$2,full_runs=$3,part_runs=$4,updated_by=$5,updated_at=now() WHERE singleton AND version=$1`, next.Version, next.TargetSeconds, next.FullRuns, next.PartRuns, subject)
	if err != nil {
		return next, err
	}
	if tag.RowsAffected() != 1 {
		return next, errSettingsConflict
	}
	next.Version++
	_, err = tx.Exec(ctx, `INSERT INTO platform_authoring_policy_history(version,target_seconds,full_runs,part_runs,updated_by) VALUES ($1,$2,$3,$4,$5)`, next.Version, next.TargetSeconds, next.FullRuns, next.PartRuns, subject)
	if err != nil {
		return next, err
	}
	return next, tx.Commit(ctx)
}

func (h *handler) authoringSettings(w http.ResponseWriter, r *http.Request, subject string) {
	repo, ok := h.repo.(settingsRepository)
	if !ok || r.URL.RawQuery != "" || (r.Method != http.MethodGet && r.Method != http.MethodPut) {
		writeError(w, 404, "AUTHORING_SETTINGS_UNAVAILABLE")
		return
	}
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: "authoring-settings", Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if r.Method == http.MethodGet {
		policy, err := repo.AuthoringPolicy(r.Context())
		if err != nil {
			writeError(w, 503, "AUTHORING_SETTINGS_UNAVAILABLE")
			return
		}
		writeJSON(w, 200, policy)
		return
	}
	var next authoringpolicy.Policy
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&next); err != nil || next.Validate() != nil {
		writeError(w, 400, "AUTHORING_SETTINGS_INVALID")
		return
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		writeError(w, 400, "AUTHORING_SETTINGS_INVALID")
		return
	}
	saved, err := repo.UpdateAuthoringPolicy(r.Context(), next, subject)
	if errors.Is(err, errSettingsConflict) {
		writeError(w, 409, "AUTHORING_SETTINGS_CHANGED")
		return
	}
	if err != nil {
		writeError(w, 503, "AUTHORING_SETTINGS_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, saved)
}
