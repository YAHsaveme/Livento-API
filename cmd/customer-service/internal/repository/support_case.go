package repository

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/supportport"
	"github.com/livento/livento/pkg/admincommand"
)

type supportTx struct{ tx pgx.Tx }

var _ supportport.SupportRepository = (*PostgresRepository)(nil)
var _ supportport.SupportTx = (*supportTx)(nil)

func (r *PostgresRepository) WithSupportTx(ctx context.Context, subject, key string, fn func(supportport.SupportTx) error) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	// Serialize a command key before loading a case. Case row locks separately
	// serialize different keys racing with the same expected version.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "support:"+subject+":"+key); err != nil {
		return err
	}
	if err = fn(&supportTx{tx}); err != nil {
		return supportDBError(err)
	}
	return supportDBError(tx.Commit(ctx))
}
func supportDBError(err error) error {
	var p *pgconn.PgError
	if errors.As(err, &p) {
		switch p.Code {
		case "23505":
			return admincommand.ErrConflict
		case "23503":
			return admincommand.ErrNotFound
		case "23514", "22P02":
			return admincommand.ErrInvalid
		}
	}
	return err
}
func (t *supportTx) Receipt(ctx context.Context, subject, key string) (supportport.SupportReceipt, error) {
	var r supportport.SupportReceipt
	var raw []byte
	err := t.tx.QueryRow(ctx, `SELECT request_hash,result FROM public.customer_support_command_receipts WHERE operator_subject=$1::uuid AND idempotency_key=$2::uuid`, subject, key).Scan(&r.Hash, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, admincommand.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(raw, &r.Result)
	}
	return r, err
}
func (t *supportTx) SaveReceipt(ctx context.Context, subject, session, key string, r supportport.SupportReceipt) error {
	raw, err := json.Marshal(r.Result)
	if err != nil {
		return err
	}
	_, err = t.tx.Exec(ctx, `INSERT INTO public.customer_support_command_receipts(operator_subject,session_jti,idempotency_key,request_hash,result) VALUES($1::uuid,$2::uuid,$3::uuid,$4,$5::jsonb)`, subject, session, key, r.Hash, raw)
	return err
}

const supportColumns = `id,requester_id,tenant_id,inquiry_id,conversation_id,feedback_id,category,priority,status,assignee,title,summary,internal_context,version,created_at,updated_at,resolved_at,resolution_code,resolution_summary`

func (t *supportTx) Load(ctx context.Context, id string) (domain.SupportCase, error) {
	var c domain.SupportCase
	var raw []byte
	err := t.tx.QueryRow(ctx, `SELECT row_to_json(s) FROM (SELECT `+supportColumns+` FROM public.customer_support_cases WHERE id=$1::uuid FOR UPDATE) s`, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, admincommand.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	return c, err
}
func (t *supportTx) ValidateOrigins(ctx context.Context, c domain.SupportCase) error {
	// All origin queries select identity/consent metadata only. Feedback text,
	// inquiry contact values and conversation tokens never enter the command.
	if c.TenantID != "" {
		var ok bool
		err := t.tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.tenant_members WHERE tenant_id=$1::uuid AND user_id=$2::uuid)`, c.TenantID, c.RequesterID).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return domain.ErrForbidden
		}
	}
	if c.FeedbackID != "" {
		var user, tenant string
		var consent bool
		err := t.tx.QueryRow(ctx, `SELECT user_id::text,tenant_id::text,allow_follow_up FROM public.customer_feedback WHERE id=$1::uuid FOR SHARE`, c.FeedbackID).Scan(&user, &tenant, &consent)
		if errors.Is(err, pgx.ErrNoRows) {
			return admincommand.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !consent || user != c.RequesterID || tenant != c.TenantID {
			return domain.ErrForbidden
		}
	}
	for _, origin := range []struct{ id, query string }{{c.InquiryID, `SELECT coalesce(user_id::text,'') FROM public.customer_inquiries WHERE id=$1::uuid FOR SHARE`}, {c.ConversationID, `SELECT coalesce(user_id::text,'') FROM public.support_conversations WHERE id=$1::uuid FOR SHARE`}} {
		if origin.id == "" {
			continue
		}
		var user string
		err := t.tx.QueryRow(ctx, origin.query, origin.id).Scan(&user)
		if errors.Is(err, pgx.ErrNoRows) {
			return admincommand.ErrNotFound
		}
		if err != nil {
			return err
		}
		if user != c.RequesterID {
			return domain.ErrForbidden
		}
	}
	return nil
}
func (t *supportTx) Save(ctx context.Context, c domain.SupportCase, create bool) error {
	args := []any{c.ID, c.RequesterID, c.TenantID, c.InquiryID, c.ConversationID, c.FeedbackID, c.Category, c.Priority, c.Status, c.Assignee, c.Title, c.Summary, c.InternalContext, c.Version, c.CreatedAt, c.UpdatedAt, c.ResolvedAt, c.ResolutionCode, c.ResolutionSummary}
	sql := `INSERT INTO public.customer_support_cases (` + supportColumns + `) VALUES($1::uuid,$2::uuid,nullif($3,'')::uuid,nullif($4,'')::uuid,nullif($5,'')::uuid,nullif($6,'')::uuid,$7,$8,$9,nullif($10,'')::uuid,$11,$12,$13,$14,$15,$16,$17,$18,$19)`
	if !create {
		sql = `UPDATE public.customer_support_cases SET inquiry_id=nullif($4,'')::uuid,conversation_id=nullif($5,'')::uuid,feedback_id=nullif($6,'')::uuid,priority=$8,status=$9,assignee=nullif($10,'')::uuid,version=$14,updated_at=$16,resolved_at=$17,resolution_code=$18,resolution_summary=$19 WHERE id=$1::uuid AND requester_id=$2::uuid AND tenant_id IS NOT DISTINCT FROM nullif($3,'')::uuid AND category=$7 AND title=$11 AND summary=$12 AND internal_context=$13 AND created_at=$15 AND version=$14-1`
	}
	tag, err := t.tx.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() != 1 {
		return admincommand.ErrConflict
	}
	return err
}
func (t *supportTx) Append(ctx context.Context, e domain.SupportEvent) error {
	_, err := t.tx.Exec(ctx, `INSERT INTO public.customer_support_case_events(case_id,version,kind,operator_subject,session_jti,status,priority,assignee,resolution_code,created_at) VALUES($1::uuid,$2,$3,$4::uuid,$5::uuid,$6,$7,nullif($8,'')::uuid,$9,$10)`, e.CaseID, e.Version, e.Kind, e.OperatorSubject, e.SessionJTI, e.Status, e.Priority, e.Assignee, e.ResolutionCode, e.CreatedAt)
	return err
}
