package repository

import (
	"context"
	"encoding/json"
)

// An explicit allowlist prevents password hashes, OAuth ids, refresh tokens and
// other members' personal details from entering the download.
func (r *postgresAuthRepo) ExportAccount(ctx context.Context, id string) (json.RawMessage, error) {
	var raw []byte
	err := r.db.QueryRow(ctx, `SELECT jsonb_build_object(
 'scope','account_profile_and_memberships','generated_at',CURRENT_TIMESTAMP,
 'account',jsonb_build_object('id',u.id,'email',u.email,'full_name',u.full_name,'created_at',u.created_at,'email_verified_at',u.email_verified_at),
 'contact_profile',(SELECT jsonb_build_object('phone_e164',p.phone_e164,'phone_verified_at',p.phone_verified_at,
 'survey_email_consent',p.survey_email_consent,'survey_phone_consent',p.survey_phone_consent,'consent_updated_at',p.consent_updated_at)
 FROM customer_contact_profiles p WHERE p.user_id=u.id),
 'workspaces',COALESCE((SELECT jsonb_agg(jsonb_build_object('id',t.id,'name',t.name,'role',m.role,'joined_at',m.joined_at) ORDER BY m.joined_at)
 FROM tenant_members m JOIN tenants t ON t.id=m.tenant_id WHERE m.user_id=u.id),'[]'::jsonb),
 'legal_consents',COALESCE((SELECT jsonb_agg(jsonb_build_object('version',version,'accepted_at',accepted_at) ORDER BY accepted_at)
 FROM account_legal_consents c WHERE c.user_id=u.id),'[]'::jsonb))
 FROM users u WHERE u.id=$1 AND u.is_active`, id).Scan(&raw)
	return json.RawMessage(raw), err
}
