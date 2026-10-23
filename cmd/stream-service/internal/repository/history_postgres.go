package repository

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

type postgresHistoryRepository struct{ db *pgxpool.Pool }

func NewPostgresHistoryRepository(db *pgxpool.Pool) domain.HistoryRepository {
	return &postgresHistoryRepository{db: db}
}

// historyBase is the one definition of "the sessions of this window and filter" shared by the page and the summary,
// so the totals always describe exactly the list the merchant is looking at. Drafts are projects, not sessions.
const historyBase = `
 timed AS (
  SELECT s.id, s.title, s.status, s.platform_connection_id, s.actual_start_at, s.actual_end_at,
         s.scheduled_start_at,
         COALESCE(s.actual_start_at, s.created_at) AS sort_at,
         CASE WHEN s.actual_start_at IS NOT NULL AND s.status IN ('ended','failed','canceled') THEN COALESCE(s.actual_end_at,s.actual_start_at)
              WHEN s.status IN ('ended','failed','canceled') THEN COALESCE(s.actual_end_at, s.created_at)
              WHEN s.actual_start_at IS NOT NULL THEN s.actual_start_at
              WHEN s.status = 'scheduled' THEN s.scheduled_start_at
              ELSE s.created_at END AS display_at,
         CASE WHEN s.actual_start_at IS NOT NULL AND s.actual_end_at IS NOT NULL AND s.status IN ('ended','failed','canceled') THEN 'ended'
              WHEN s.actual_start_at IS NOT NULL THEN 'started'
              WHEN s.status = 'failed' THEN 'failed'
              WHEN s.status = 'canceled' THEN 'canceled'
              WHEN s.status = 'scheduled' THEN 'scheduled'
              ELSE 'created' END AS time_kind
    FROM stream_sessions s
   WHERE s.tenant_id = $1
     AND s.status <> 'draft'
     AND ($4::text = '' OR s.status = $4)
 ),
 base AS (SELECT * FROM timed WHERE sort_at >= $2 AND sort_at < $3),
 joined AS (
  SELECT b.*, t.reason_code, t.failure_class, m.billed_ms
    FROM base b
    LEFT JOIN LATERAL (
      SELECT o.reason_code, o.failure_class FROM ai_runtime_terminal_outcomes o
       WHERE o.tenant_id = $1 AND o.stream_session_id = b.id ORDER BY o.terminal_at DESC LIMIT 1) t ON true
    LEFT JOIN LATERAL (
      SELECT SUM(m.billed_ms_total)::bigint AS billed_ms FROM live_credit_session_meters m
       WHERE m.tenant_id = $1 AND m.business_session_id = b.id::text HAVING COUNT(*) > 0) m ON true
 )`

const historyPageSQL = `WITH` + historyBase + `
SELECT j.id::text, j.title, j.status, COALESCE(j.platform_connection_id::text, ''), pc.account_name,
       j.actual_start_at, j.actual_end_at, j.scheduled_start_at, j.sort_at, j.display_at, j.time_kind,
       COALESCE(j.reason_code, ''), COALESCE(j.failure_class, ''), j.billed_ms
  FROM joined j
  LEFT JOIN platform_connections pc ON pc.tenant_id = $1 AND pc.id = j.platform_connection_id
 WHERE ($5::timestamptz IS NULL OR (j.sort_at, j.id) < ($5::timestamptz, $6::uuid))
 ORDER BY j.sort_at DESC, j.id DESC
 LIMIT $7`

const historySummarySQL = `WITH` + historyBase + `
SELECT count(*),
       count(*) FILTER (WHERE status IN ('ended','canceled','failed')),
       count(*) FILTER (WHERE reason_code = 'normal_end'),
       count(*) FILTER (WHERE reason_code IS NOT NULL AND reason_code <> 'pre_live_cancel'),
       SUM((EXTRACT(EPOCH FROM (actual_end_at - actual_start_at)) * 1000)::bigint)
         FILTER (WHERE actual_start_at IS NOT NULL AND actual_end_at IS NOT NULL AND actual_end_at >= actual_start_at),
       count(*) FILTER (WHERE actual_start_at IS NOT NULL AND (actual_end_at IS NULL OR actual_end_at < actual_start_at)),
       SUM(billed_ms),
       count(*) FILTER (WHERE actual_start_at IS NOT NULL AND billed_ms IS NULL)
  FROM joined`

func (r *postgresHistoryRepository) ListHistory(ctx context.Context, f domain.HistoryFilter) (*domain.HistoryResult, error) {
	tx, err := r.db.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Row security on the ledger/meter/terminal tables is keyed on app.current_tenant; every query also filters by
	// tenant_id itself, so isolation does not depend on this setting alone.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, f.TenantID); err != nil {
		return nil, err
	}

	var cursorAt any
	var cursorID any
	if f.Cursor != nil {
		cursorAt, cursorID = f.Cursor.SortAt, f.Cursor.ID
	}
	rows, err := tx.Query(ctx, historyPageSQL, f.TenantID, f.From, f.To, string(f.Status), cursorAt, cursorID, f.Limit+1)
	if err != nil {
		return nil, err
	}
	items := make([]*domain.HistoryItem, 0, f.Limit+1)
	for rows.Next() {
		var (
			it              domain.HistoryItem
			status          string
			reason, failure string
			start, end      *time.Time
			billed          *int64
			pageName        *string
		)
		if err := rows.Scan(&it.ID, &it.Title, &status, &it.PlatformConnection, &pageName, &start, &end,
			&it.ScheduledStartAt, &it.SortAt, &it.DisplayAt, &it.TimeKind, &reason, &failure, &billed); err != nil {
			rows.Close()
			return nil, err
		}
		it.Status = domain.StreamStatus(status)
		it.PageName, it.StartedAt, it.EndedAt, it.CreditUsedMS = pageName, start, end, billed
		it.WentLive = start != nil
		if start != nil && end != nil && !end.Before(*start) {
			ms := end.Sub(*start).Milliseconds()
			it.DurationMS = &ms
		}
		it.EndReason = domain.ClassifyEndReason(it.Status, reason, failure)
		it.EndReasonLabel, it.NextStep = it.EndReason.Label(), it.EndReason.NextStep()
		items = append(items, &it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	result := &domain.HistoryResult{From: f.From, To: f.To}
	if len(items) > f.Limit {
		last := items[f.Limit-1]
		result.NextCursor = domain.HistoryCursor{SortAt: last.SortAt, ID: last.ID}.Encode()
		items = items[:f.Limit]
	}
	result.Items = items

	var s domain.HistorySummary
	var finishedWithTerminal int64
	var durMS, creditMS *int64
	if err := tx.QueryRow(ctx, historySummarySQL, f.TenantID, f.From, f.To, string(f.Status)).Scan(
		&s.Sessions, &s.FinishedSessions, &s.NormalEndSessions, &finishedWithTerminal, &durMS, &s.DurationUnknown, &creditMS, &s.CreditUnknown); err != nil {
		return nil, err
	}
	s.LiveDurationMS, s.CreditUsedMS = durMS, creditMS
	if finishedWithTerminal > 0 {
		rate := float64(s.NormalEndSessions) / float64(finishedWithTerminal)
		s.NormalEndRate = &rate
	}
	s.NotMeasured = []string{"viewers", "orders", "revenue"}
	result.Summary = &s
	return result, tx.Commit(ctx)
}
