package repository

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// feedbackTeamTemplate is the outbox template of a new-feedback notice to the team.
const feedbackTeamTemplate = "feedback_team_new"

// maxFeedbackExcerpt caps the quoted feedback text in the team email (and the queue payload).
const maxFeedbackExcerpt = 200

// FeedbackTeamNotifier queues the internal (team) email of a new customer feedback. It is best effort: the caller runs
// it in a savepoint and ignores its failure, so an email problem can never fail a submission.
type FeedbackTeamNotifier interface {
	TeamEvent(ctx context.Context, tx pgx.Tx, tenantID, template string, payload map[string]any, dedupe string) error
}

// WithFeedbackTeamNotifier installs the feedback team email port (nil keeps it off).
func (r *PostgresRepository) WithFeedbackTeamNotifier(n FeedbackTeamNotifier) *PostgresRepository {
	r.feedbackTeam = n
	return r
}

// feedbackExcerpt quotes the feedback for the team email: at most maxFeedbackExcerpt runes, cut on rune boundaries
// (never mid UTF-8 sequence) and marked with an ellipsis.
func feedbackExcerpt(message string) string {
	excerpt := truncate(message, maxFeedbackExcerpt)
	if utf8.RuneCountInString(message) > utf8.RuneCountInString(excerpt) {
		excerpt += "…"
	}
	return excerpt
}

// feedbackTeamMail queues the team email inside a savepoint of the feedback transaction; any failure rolls back only
// the savepoint and is logged without the feedback content or the recipients, so the submission still commits. The
// tenant setting is already on the outer transaction (inboxScope sets it first), so a rolled-back savepoint cannot
// lose it.
func (r *PostgresRepository) feedbackTeamMail(ctx context.Context, tx pgx.Tx, tenant string, f *domain.Feedback) {
	if r.feedbackTeam == nil {
		return
	}
	payload := map[string]any{"category": f.Category, "message_excerpt": feedbackExcerpt(f.Message),
		"created_at": f.CreatedAt.Format(time.RFC3339), "allow_follow_up": f.AllowFollowUp}
	if f.Rating != nil {
		payload["rating"] = *f.Rating
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		slog.WarnContext(ctx, "feedback team email skipped", "error", err)
		return
	}
	defer sp.Rollback(ctx) //nolint:errcheck // no-op after Commit
	// The workspace name is what the admin Feedback page shows. It is read INSIDE the savepoint: a database error on
	// this query would abort the outer feedback transaction, but here it only rolls the savepoint back.
	var workspace string
	if err = sp.QueryRow(ctx, `SELECT name FROM tenants WHERE id=$1`, tenant).Scan(&workspace); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		slog.WarnContext(ctx, "feedback team email skipped", "error", err)
		return
	}
	if strings.TrimSpace(workspace) != "" {
		payload["workspace_name"] = workspace
	}
	if err = r.feedbackTeam.TeamEvent(ctx, sp, tenant, feedbackTeamTemplate, payload, f.ID); err != nil {
		slog.WarnContext(ctx, "feedback team email skipped", "error", err)
		return
	}
	if err = sp.Commit(ctx); err != nil {
		slog.WarnContext(ctx, "feedback team email skipped", "error", err)
	}
}
