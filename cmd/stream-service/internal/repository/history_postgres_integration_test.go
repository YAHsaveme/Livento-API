package repository

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// Real-PostgreSQL suite (every migration applied; scripts/test-m6-postgres.sh). Skipped without the variable.
type historyEnv struct {
	db     *pgxpool.Pool
	repo   domain.HistoryRepository
	tenant string
	host   string
	cfg    string
	conn   string
}

func newHistoryEnv(t *testing.T) *historyEnv {
	t.Helper()
	url := os.Getenv("LIVENTO_M6_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("LIVENTO_M6_TEST_DATABASE_URL is not set")
	}
	db, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	e := &historyEnv{db: db, repo: NewPostgresHistoryRepository(db)}
	e.tenant, e.host, e.cfg, e.conn = e.newTenant(t)
	return e
}

func (e *historyEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.db.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

func (e *historyEnv) newTenant(t *testing.T) (tenant, host, cfg, conn string) {
	t.Helper()
	tenant, host, cfg, conn = uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	var user string
	if err := e.db.QueryRow(context.Background(), `INSERT INTO users (email, password_hash, full_name) VALUES ($1,'x','N') RETURNING id`, tenant+"@example.com").Scan(&user); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `INSERT INTO tenants (id, name, slug, created_by) VALUES ($1,'T',$2,$3)`, tenant, "t-"+tenant, user)
	e.exec(t, `INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1,$2,'host')`, host, tenant)
	e.exec(t, `INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1,$2,$3,1,'active')`, cfg, host, tenant)
	e.exec(t, `INSERT INTO platform_connections (id, tenant_id, platform, external_account_id, account_name) VALUES ($1,$2,'facebook',$3,'Trang Bán Hàng')`, conn, tenant, uuid.NewString())
	return
}

// session inserts a stream session of tenant e.tenant and returns its id.
func (e *historyEnv) session(t *testing.T, title, status string, start, end *time.Time, scheduled time.Time) string {
	t.Helper()
	id := uuid.NewString()
	e.exec(t, `INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform, platform_account_id, platform_connection_id,
		status, scheduled_start_at, actual_start_at, actual_end_at) VALUES ($1,$2,$3,$4,$5,'tiktok','acc',$6,$7,$8,$9,$10)`,
		id, e.tenant, e.host, e.cfg, title, e.conn, status, scheduled, start, end)
	return id
}

func (e *historyEnv) terminal(t *testing.T, session, phase, reason, failureClass, outcome string, at time.Time) {
	t.Helper()
	rec := "tr:" + strings.Repeat("a", 64)
	rec = rec[:3] + strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")[:64]
	e.exec(t, `INSERT INTO ai_runtime_terminal_outcomes (tenant_id, stream_session_id, generation, runtime_session_id, terminal_record_id, record_hash,
		terminal_phase, reason_code, failure_class, business_outcome, source, terminal_sequence, first_ai_broadcast, terminal_at, recorded_at)
		VALUES ($1,$2,'g1','rt1',$3,$4,$5,$6,NULLIF($7,''),$8,'runtime',1,$10,$9,$9)`,
		e.tenant, session, rec, strings.Repeat("b", 64), phase, reason, failureClass, outcome, at, reason != "pre_live_cancel")
}

func (e *historyEnv) meter(t *testing.T, session string, billedMS int64) {
	t.Helper()
	e.exec(t, `INSERT INTO live_credit_session_meters (tenant_id, business_session_id, runtime_session_id, generation, billed_ms_total) VALUES ($1,$2,'rt1','g1',$3)`, e.tenant, session, billedMS)
}

func tp(ts time.Time) *time.Time { return &ts }

func historyFilter(tenant string, from, to time.Time) domain.HistoryFilter {
	return domain.HistoryFilter{TenantID: tenant, From: from, To: to, Limit: 50}
}

func TestHistoryListsTheOwnTenantOnlyWithReasonsCreditsAndMissingDataAsNil(t *testing.T) {
	e := newHistoryEnv(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)

	normal := e.session(t, "Phiên bình thường", "ended", tp(base), tp(base.Add(2*time.Minute)), base)
	e.terminal(t, normal, "ended", "normal_end", "", "ENDED", base.Add(2*time.Minute))
	e.meter(t, normal, 120_000)

	failed := e.session(t, "Phiên lỗi", "failed", tp(base.Add(time.Hour)), tp(base.Add(time.Hour+time.Minute)), base.Add(time.Hour))
	e.terminal(t, failed, "failed", "execution_failed", "platform_failed", "FAILED", base.Add(time.Hour+time.Minute))

	noData := e.session(t, "Phiên thiếu dữ liệu", "ended", tp(base.Add(2*time.Hour)), nil, base.Add(2*time.Hour)) // no end time, no meter, no terminal
	canceled := e.session(t, "Huỷ trước", "canceled", nil, tp(base.Add(3*time.Hour)), base.Add(3*time.Hour))
	e.terminal(t, canceled, "ended", "pre_live_cancel", "", "CANCELED", base.Add(3*time.Hour))
	e.exec(t, `UPDATE stream_sessions SET created_at=$2 WHERE id=$1`, canceled, base.Add(3*time.Hour)) // never-live sessions sort by creation
	e.session(t, "Dự án nháp", "draft", nil, nil, base.Add(4*time.Hour))                               // drafts are projects, never listed

	// another tenant with its own session in the same window
	other := &historyEnv{db: e.db, repo: e.repo}
	other.tenant, other.host, other.cfg, other.conn = e.newTenant(t)
	foreign := other.session(t, "Của người khác", "ended", tp(base), tp(base.Add(time.Minute)), base)
	other.meter(t, foreign, 999_000)

	res, err := e.repo.ListHistory(ctx, historyFilter(e.tenant, base.Add(-time.Hour), base.Add(24*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]*domain.HistoryItem{}
	for _, it := range res.Items {
		byTitle[it.Title] = it
	}
	if len(res.Items) != 4 || byTitle["Của người khác"] != nil || byTitle["Dự án nháp"] != nil {
		t.Fatalf("only this tenant's 4 non-draft sessions, got %d", len(res.Items))
	}

	n := byTitle["Phiên bình thường"]
	if n.EndReason != domain.EndReasonNormal || n.DurationMS == nil || *n.DurationMS != 120_000 || n.CreditUsedMS == nil || *n.CreditUsedMS != 120_000 ||
		n.PageName == nil || *n.PageName != "Trang Bán Hàng" || !n.WentLive {
		t.Fatalf("normal session: %+v", n)
	}
	f := byTitle["Phiên lỗi"]
	if f.EndReason != domain.EndReasonPlatformError || f.NextStep == "" || f.CreditUsedMS != nil {
		t.Fatalf("failed session: %+v", f)
	}
	nd := byTitle["Phiên thiếu dữ liệu"]
	if nd.DurationMS != nil || nd.CreditUsedMS != nil || nd.EndReason != domain.EndReasonUnknown {
		t.Fatalf("missing data must be nil/unknown, never zero: %+v", nd)
	}
	c := byTitle["Huỷ trước"]
	if c.EndReason != domain.EndReasonCanceledBefore || c.WentLive {
		t.Fatalf("canceled session: %+v", c)
	}

	s := res.Summary
	if s.Sessions != 4 || s.FinishedSessions != 4 || s.NormalEndSessions != 1 {
		t.Fatalf("summary counts: %+v", s)
	}
	if s.NormalEndRate == nil || *s.NormalEndRate != 0.5 { // normal 1 of {normal, failed}: the cancel before going live is not counted
		t.Fatalf("normal end rate: %v", s.NormalEndRate)
	}
	if s.LiveDurationMS == nil || *s.LiveDurationMS != 180_000 || s.DurationUnknown != 1 {
		t.Fatalf("duration total %v unknown %d", s.LiveDurationMS, s.DurationUnknown)
	}
	if s.CreditUsedMS == nil || *s.CreditUsedMS != 120_000 || s.CreditUnknown != 2 {
		t.Fatalf("credit total %v unknown %d (the other tenant's 999000 must not leak)", s.CreditUsedMS, s.CreditUnknown)
	}
	_ = noData
}

func TestHistorySummaryIsNilNotZeroWhenNothingIsMeasured(t *testing.T) {
	e := newHistoryEnv(t)
	base := time.Now().UTC().Add(-time.Hour)
	res, err := e.repo.ListHistory(context.Background(), historyFilter(e.tenant, base.Add(-time.Hour), base.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	s := res.Summary
	if len(res.Items) != 0 || s.Sessions != 0 || s.LiveDurationMS != nil || s.CreditUsedMS != nil || s.NormalEndRate != nil {
		t.Fatalf("an empty window has no durations, credits or rate (nil, not 0): %+v", s)
	}
}

func TestHistoryPagingIsStableWhileNewSessionsArrive(t *testing.T) {
	e := newHistoryEnv(t)
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Second).Add(-48 * time.Hour)
	var ids []string
	for i := 0; i < 5; i++ {
		start := base.Add(time.Duration(i) * time.Hour)
		ids = append(ids, e.session(t, "S", "ended", tp(start), tp(start.Add(time.Minute)), start))
	}
	// two sessions with the SAME start time still page deterministically (tie broken by id)
	tie := base.Add(10 * time.Hour)
	ids = append(ids, e.session(t, "S", "ended", tp(tie), tp(tie.Add(time.Minute)), tie), e.session(t, "S", "ended", tp(tie), tp(tie.Add(time.Minute)), tie))

	f := historyFilter(e.tenant, base.Add(-time.Hour), time.Now().UTC().Add(time.Hour))
	f.Limit = 3
	first, err := e.repo.ListHistory(ctx, f)
	if err != nil || len(first.Items) != 3 || first.NextCursor == "" {
		t.Fatalf("first page: %d %q %v", len(first.Items), first.NextCursor, err)
	}
	// a NEWER session arrives between the two requests: it must not shift or duplicate the next page
	newer := time.Now().UTC().Add(-time.Minute)
	e.session(t, "Mới", "ended", tp(newer), tp(newer.Add(time.Second)), newer)

	cur, _ := domain.DecodeHistoryCursor(first.NextCursor)
	f.Cursor = cur
	second, err := e.repo.ListHistory(ctx, f)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, it := range append(first.Items, second.Items...) {
		if seen[it.ID] {
			t.Fatalf("session %s appears on two pages", it.ID)
		}
		seen[it.ID] = true
	}
	f.Cursor = nil
	if second.NextCursor != "" {
		next, _ := domain.DecodeHistoryCursor(second.NextCursor)
		f.Cursor = next
		third, err := e.repo.ListHistory(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range third.Items {
			if seen[it.ID] {
				t.Fatalf("session %s appears on two pages", it.ID)
			}
			seen[it.ID] = true
		}
	}
	for _, id := range ids {
		if !seen[id] {
			t.Fatalf("session %s was skipped by paging", id)
		}
	}
}

func TestHistoryStatusFilterAndWindowApplyToTheSummaryToo(t *testing.T) {
	e := newHistoryEnv(t)
	base := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
	ok := e.session(t, "ok", "ended", tp(base), tp(base.Add(time.Minute)), base)
	e.terminal(t, ok, "ended", "normal_end", "", "ENDED", base.Add(time.Minute))
	bad := e.session(t, "bad", "failed", tp(base), tp(base.Add(time.Minute)), base)
	e.terminal(t, bad, "failed", "execution_failed", "media_failed", "FAILED", base.Add(time.Minute))
	e.session(t, "old", "ended", tp(base.Add(-100*24*time.Hour)), tp(base.Add(-100*24*time.Hour+time.Minute)), base.Add(-100*24*time.Hour))

	f := historyFilter(e.tenant, base.Add(-time.Hour), base.Add(time.Hour))
	f.Status = domain.StatusFailed
	res, err := e.repo.ListHistory(context.Background(), f)
	if err != nil || len(res.Items) != 1 || res.Items[0].Title != "bad" || res.Summary.Sessions != 1 || res.Summary.NormalEndSessions != 0 {
		t.Fatalf("filter must narrow list and summary alike: %+v %v", res, err)
	}
	f.Status = ""
	res, _ = e.repo.ListHistory(context.Background(), f)
	if len(res.Items) != 2 || res.Summary.Sessions != 2 {
		t.Fatalf("the 100-day-old session is outside the window: %d", len(res.Items))
	}
}

// Production runs as a login that does not own the tables, so row security applies. A read-only login with SELECT
// on the four tables must still see this tenant's rows (the transaction sets app.current_tenant) and nobody else's.
func TestHistoryWorksForANonOwnerLoginUnderRowSecurity(t *testing.T) {
	e := newHistoryEnv(t)
	ctx := context.Background()
	const role = "m6_history_reader"
	e.exec(t, `DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '`+role+`') THEN
		CREATE ROLE `+role+` LOGIN PASSWORD 'pw' NOSUPERUSER NOBYPASSRLS; END IF; END $$`)
	e.exec(t, `GRANT SELECT ON stream_sessions, ai_runtime_terminal_outcomes, live_credit_session_meters, platform_connections TO `+role)
	u, _ := url.Parse(os.Getenv("LIVENTO_M6_TEST_DATABASE_URL"))
	u.User = url.UserPassword(role, "pw")
	reader, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)

	base := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
	mine := e.session(t, "Của tôi", "ended", tp(base), tp(base.Add(time.Minute)), base)
	e.terminal(t, mine, "ended", "normal_end", "", "ENDED", base.Add(time.Minute))
	e.meter(t, mine, 60_000)
	other := &historyEnv{db: e.db, repo: e.repo}
	other.tenant, other.host, other.cfg, other.conn = e.newTenant(t)
	foreign := other.session(t, "Của người khác", "ended", tp(base), tp(base.Add(time.Minute)), base)
	other.meter(t, foreign, 777_000)

	res, err := NewPostgresHistoryRepository(reader).ListHistory(ctx, historyFilter(e.tenant, base.Add(-time.Hour), base.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].CreditUsedMS == nil || *res.Items[0].CreditUsedMS != 60_000 || res.Items[0].EndReason != domain.EndReasonNormal {
		t.Fatalf("a non-owner login must see this tenant's session with credit and reason: %+v", res.Items)
	}
	if res.Summary.CreditUsedMS == nil || *res.Summary.CreditUsedMS != 60_000 {
		t.Fatalf("the other tenant's credit must not appear: %v", res.Summary.CreditUsedMS)
	}
}

func TestHistoryCountsAStartedSessionWithoutAnEndAsDurationUnknown(t *testing.T) {
	e := newHistoryEnv(t)
	base := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	done := e.session(t, "xong", "ended", tp(base), tp(base.Add(time.Minute)), base)
	e.terminal(t, done, "ended", "normal_end", "", "ENDED", base.Add(time.Minute))
	e.session(t, "đang live", "live", tp(base.Add(time.Hour)), nil, base.Add(time.Hour)) // no end yet
	res, err := e.repo.ListHistory(context.Background(), historyFilter(e.tenant, base.Add(-time.Hour), base.Add(3*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	s := res.Summary
	if s.LiveDurationMS == nil || *s.LiveDurationMS != 60_000 || s.DurationUnknown != 1 {
		t.Fatalf("the live session has no duration yet and must be counted as unknown: total %v unknown %d", s.LiveDurationMS, s.DurationUnknown)
	}
}

// With sequential scans disabled the planner must choose the history index for the page query: proves the index
// matches the state-aware display timestamp predicate and order.
func TestHistoryPageQueryCanUseTheHistoryIndex(t *testing.T) {
	e := newHistoryEnv(t)
	ctx := context.Background()
	tx, err := e.db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rows, err := tx.Query(ctx, `EXPLAIN `+historyPageSQL, e.tenant, now.Add(-time.Hour), now, "", nil, nil, 21)
	if err != nil {
		t.Fatal(err)
	}
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	rows.Close()
	if !strings.Contains(plan.String(), "idx_stream_sessions_history_display") {
		t.Fatalf("the page query does not use the history index:\n%s", plan.String())
	}
}
