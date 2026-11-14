package repository

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func (r *PostgresRepository) SubmitFeedback(ctx context.Context, tenant, user, key string, in domain.FeedbackInput) (*domain.Feedback, bool, error) {
	tx, err := r.inboxScope(ctx, tenant, user)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	// Serialize per user, including across workspaces and service replicas.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 15))`, user); err != nil {
		return nil, false, err
	}
	id := uuid.NewString()
	if key != "" {
		// A namespaced UUID stores the retry identity in the existing primary key.
		id = uuid.NewSHA1(uuid.NameSpaceOID, []byte("customer-feedback:"+tenant+":"+user+":"+key)).String()
		var old domain.Feedback
		err = tx.QueryRow(ctx, `SELECT id,category,rating,message,allow_follow_up,source,created_at FROM customer_feedback WHERE id=$1 AND tenant_id=$2 AND user_id=$3`, id, tenant, user).Scan(&old.ID, &old.Category, &old.Rating, &old.Message, &old.AllowFollowUp, &old.Source, &old.CreatedAt)
		if err == nil {
			a, _ := json.Marshal(old.FeedbackInput)
			b, _ := json.Marshal(in)
			if string(a) != string(b) {
				return nil, false, domain.ErrFeedbackConflict
			}
			return &old, false, tx.Commit(ctx)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, false, err
		}
	}
	var count int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM customer_feedback WHERE user_id=$1 AND created_at>now()-interval '10 minutes'`, user).Scan(&count); err != nil {
		return nil, false, err
	}
	if count >= 5 {
		return nil, false, domain.ErrFeedbackRate
	}
	out := &domain.Feedback{FeedbackInput: in, ID: id, Source: "studio"}
	err = tx.QueryRow(ctx, `INSERT INTO customer_feedback(id,user_id,tenant_id,category,rating,message,allow_follow_up) VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING created_at`, id, user, tenant, in.Category, in.Rating, in.Message, in.AllowFollowUp).Scan(&out.CreatedAt)
	if err != nil {
		return nil, false, err
	}
	// Only a NEW submission notifies the team; an idempotent replay returned above and queues nothing.
	r.feedbackTeamMail(ctx, tx, tenant, out)
	return out, true, tx.Commit(ctx)
}
