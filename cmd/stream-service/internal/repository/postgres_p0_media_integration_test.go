package repository

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// PostgreSQL integration test of the P0-FB-010 D5 repository. It needs a
// disposable loopback database with every migration applied:
//
//	LIVENTO_P010_TEST_DATABASE_URL=postgres://...@127.0.0.1:PORT/livento_p010_test
//
// Without it the test SKIPS, and a skip is not evidence.
type p0Env struct {
	t                                   *testing.T
	db                                  *pgxpool.Pool
	repo                                *PostgresP0MediaRepository
	tenant, session, host, config, user string
}

func newP0Env(t *testing.T) *p0Env {
	t.Helper()
	raw := os.Getenv("LIVENTO_P010_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("set LIVENTO_P010_TEST_DATABASE_URL for the P0-FB-010 PostgreSQL integration test")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_p010_test" {
		t.Fatal("requires a loopback livento_p010_test database")
	}
	db, err := pgxpool.New(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	e := &p0Env{t: t, db: db, repo: NewPostgresP0MediaRepository(db),
		tenant: uuid.NewString(), session: uuid.NewString(), host: uuid.NewString(), config: uuid.NewString(), user: uuid.NewString()}
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'x')`, e.user, e.user+"@p010.test")
	e.exec(`INSERT INTO tenants (id, name, slug, created_by) VALUES ($1, 'T', $2, $3)`, e.tenant, "t-"+e.tenant, e.user)
	e.exec(`INSERT INTO ai_hosts (id, tenant_id, name) VALUES ($1, $2, 'h')`, e.host, e.tenant)
	e.exec(`INSERT INTO ai_host_configs (id, ai_host_id, tenant_id, version, status) VALUES ($1, $2, $3, 1, 'active')`, e.config, e.host, e.tenant)
	e.exec(`INSERT INTO stream_sessions (id, tenant_id, ai_host_id, ai_host_config_id, title, platform, platform_account_id, status, scheduled_start_at)
		VALUES ($1, $2, $3, $4, 'p010', 'facebook', 'page', 'preparing', now())`, e.session, e.tenant, e.host, e.config)
	return e
}

func (e *p0Env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Exec(e.t.Context(), sql, args...); err != nil {
		e.t.Fatalf("%q: %v", sql, err)
	}
}

func (e *p0Env) id(generation string) domain.MediaIdentity {
	return domain.MediaIdentity{TenantID: e.tenant, StreamSessionID: e.session, RuntimeSessionID: "rt-1", Generation: generation}
}

func TestP0MediaRepositoryLeaseIdentityAndSave(t *testing.T) {
	e := newP0Env(t)
	ctx := context.Background()
	now := time.Now().UTC()
	id := e.id(uuid.NewString())

	row, ok, err := e.repo.ClaimMediaSession(ctx, id, now, time.Minute)
	if err != nil || !ok || row.State != domain.MediaStatePending || row.Cleanup.Status != domain.MediaCleanupPending {
		t.Fatalf("claim: %+v ok=%v err=%v", row, ok, err)
	}
	// Single-flight: a second worker cannot take an unexpired lease; one row.
	if _, ok, _ := e.repo.ClaimMediaSession(ctx, id, now, time.Minute); ok {
		t.Fatal("second worker took the lease")
	}
	row.State, row.StateEnteredAt, row.DestinationID, row.EgressID = domain.MediaStateEgressStarting, now, uuid.NewString(), "EG_1"
	row.Cleanup.Refs["egress"] = "stopped"
	if err := e.repo.SaveMediaSession(ctx, row, false); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := e.repo.ClaimMediaSession(ctx, id, now, time.Minute); ok {
		t.Fatal("checkpoint released the lease")
	}
	if err := e.repo.SaveMediaSession(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	again, ok, err := e.repo.ClaimMediaSession(ctx, id, now, time.Minute)
	if err != nil || !ok || again.EgressID != "EG_1" || again.State != domain.MediaStateEgressStarting || again.Cleanup.Refs["egress"] != "stopped" {
		t.Fatalf("resume: %+v ok=%v err=%v", again, ok, err)
	}
	rows, _ := e.repo.ListMediaSessions(ctx, e.tenant, e.session)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 per identity", len(rows))
	}
	// An expired lease can be taken over.
	if _, ok, _ := e.repo.ClaimMediaSession(ctx, id, now.Add(2*time.Minute), time.Minute); !ok {
		t.Fatal("expired lease not reclaimable")
	}
	// State check constraint.
	if _, err := e.db.Exec(ctx, `UPDATE p0_media_sessions SET state = 'bogus' WHERE tenant_id = $1`, e.tenant); err == nil {
		t.Fatal("invalid state accepted")
	}
}

func TestP0MediaRepositoryEvidenceIsCreatedOnceAndProjected(t *testing.T) {
	e := newP0Env(t)
	ctx := context.Background()
	id := e.id(uuid.NewString())
	row, _, _ := e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute)
	dest := uuid.NewString()
	row.EgressID, row.DestinationID = "EG_1", dest
	_ = e.repo.SaveMediaSession(ctx, row, true)

	at := time.Now().UTC().Truncate(time.Microsecond)
	first, created, err := e.repo.RecordMediaEvidence(ctx, id, "me:abc", "turn-1", "utt-1", at)
	if err != nil || !created || first.MediaEvidenceID != "me:abc" {
		t.Fatalf("first: %+v created=%v err=%v", first, created, err)
	}
	replay, created, err := e.repo.RecordMediaEvidence(ctx, id, "me:different", "turn-2", "utt-2", at.Add(time.Hour))
	if err != nil || created || replay.MediaEvidenceID != "me:abc" || replay.OpeningTurnID != "turn-1" {
		t.Fatalf("replay: %+v created=%v err=%v", replay, created, err)
	}
	// The database refuses to rewrite it, and Save never carries it.
	if _, err := e.db.Exec(ctx, `UPDATE p0_media_sessions SET media_evidence_id = 'me:x' WHERE tenant_id = $1`, e.tenant); err == nil {
		t.Fatal("evidence rewritten")
	}
	// A second identity cannot reuse the evidence id.
	other, _, _ := e.repo.ClaimMediaSession(ctx, e.id(uuid.NewString()), time.Now(), time.Minute)
	other.EgressID = "EG_2"
	_ = e.repo.SaveMediaSession(ctx, other, true)
	if _, _, err := e.repo.RecordMediaEvidence(ctx, other.MediaIdentity, "me:abc", "t", "u", at); err == nil {
		t.Fatal("duplicate media_evidence_id accepted")
	}
	// A row cannot carry evidence without its correlation.
	if _, err := e.db.Exec(ctx, `UPDATE p0_media_sessions SET media_evidence_id = 'me:orphan' WHERE id = $1`, other.ID); err == nil {
		t.Fatal("evidence without correlation accepted")
	}

	ev, err := e.repo.GetMediaEvidence(ctx, e.tenant, "me:abc")
	if err != nil || ev.DestinationID != dest || ev.EgressID != "EG_1" || !ev.FirstBroadcastAt.Equal(at) || ev.Identity.Generation != id.Generation {
		t.Fatalf("projection: %+v err=%v", ev, err)
	}
	if _, err := e.repo.GetMediaEvidence(ctx, uuid.NewString(), "me:abc"); err == nil {
		t.Fatal("evidence readable across tenants")
	}
}

func TestP0MediaRepositoryIntervalsAreCloseOnce(t *testing.T) {
	e := newP0Env(t)
	ctx := context.Background()
	id := e.id(uuid.NewString())
	_, _, _ = e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute)
	start := time.Now().UTC().Truncate(time.Microsecond)

	for i := 0; i < 3; i++ { // repeated observations keep one open interval
		if err := e.repo.OpenMediaInterval(ctx, id, domain.MediaSourceMedia, "egress_not_active", start.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.repo.OpenMediaInterval(ctx, id, domain.MediaSourcePlatform, "ingest_unhealthy", start); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.repo.ListMediaIntervals(ctx, id); len(got) != 2 {
		t.Fatalf("intervals = %+v", got)
	}
	if err := e.repo.CloseMediaInterval(ctx, id, domain.MediaSourceMedia, start.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.CloseMediaInterval(ctx, id, domain.MediaSourceMedia, start.Add(20*time.Second)); err != nil { // no open interval: no-op
		t.Fatal(err)
	}
	got, _ := e.repo.ListMediaIntervals(ctx, id)
	closed := 0
	for _, i := range got {
		if i.Source == domain.MediaSourceMedia {
			if i.EndedAt == nil || !i.EndedAt.Equal(start.Add(10*time.Second)) {
				t.Fatalf("media interval = %+v", i)
			}
			closed++
		}
	}
	if closed != 1 {
		t.Fatalf("closed = %d", closed)
	}
	// Edits other than closing an open interval once are refused by the database.
	for _, sql := range []string{
		`UPDATE p0_media_health_intervals SET ended_at = ended_at + interval '1 second' WHERE source = 'media'`,
		`UPDATE p0_media_health_intervals SET reason = 'x' WHERE source = 'platform'`,
		`UPDATE p0_media_health_intervals SET started_at = started_at - interval '1 hour' WHERE source = 'platform'`,
	} {
		if _, err := e.db.Exec(ctx, sql); err == nil {
			t.Fatalf("interval edit accepted: %s", sql)
		}
	}
}

func TestP0MediaRepositoryWorkAndClassification(t *testing.T) {
	e := newP0Env(t)
	ctx := context.Background()
	if ok, err := e.repo.IsFacebookP0(ctx, e.tenant, e.session); err != nil || !ok {
		t.Fatalf("IsFacebookP0 = %v %v", ok, err)
	}
	e.exec(`UPDATE stream_sessions SET catalog_preparation_mode = 'legacy' WHERE id = $1`, e.session)
	if ok, _ := e.repo.IsFacebookP0(ctx, e.tenant, e.session); ok {
		t.Fatal("legacy session classified P0")
	}
	e.exec(`UPDATE stream_sessions SET catalog_preparation_mode = 'merchant_preparation_required' WHERE id = $1`, e.session)
	has := func() bool {
		items, err := e.repo.ListMediaWork(ctx, 200)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range items {
			if i.SessionID == e.session {
				return true
			}
		}
		return false
	}
	if !has() {
		t.Fatal("preparing Facebook P0 session has no work")
	}
	id := e.id(uuid.NewString())
	row, _, _ := e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute)
	e.exec(`UPDATE stream_sessions SET status = 'ended' WHERE id = $1`, e.session)
	if !has() {
		t.Fatal("ended session with an uncleaned media row has no cleanup work")
	}
	row.State, row.StateEnteredAt = domain.MediaStateCleaned, time.Now()
	_ = e.repo.SaveMediaSession(ctx, row, true)
	if has() {
		t.Fatal("cleaned session still has work")
	}
}

// evidenceRow creates a claimed session with correlated first-broadcast evidence for e's tenant.
func (e *p0Env) evidenceRow(evidenceID string) domain.MediaIdentity {
	e.t.Helper()
	ctx := context.Background()
	id := e.id(uuid.NewString())
	row, _, err := e.repo.ClaimMediaSession(ctx, id, time.Now(), time.Minute)
	if err != nil {
		e.t.Fatal(err)
	}
	row.EgressID, row.DestinationID = "EG_1", uuid.NewString()
	if err := e.repo.SaveMediaSession(ctx, row, true); err != nil {
		e.t.Fatal(err)
	}
	if _, _, err := e.repo.RecordMediaEvidence(ctx, id, evidenceID, "turn-1", "utt-1", time.Now().UTC()); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// F5: the D3 view must apply the reader's tenant RLS. Before the fix (plain owner-privileged
// view) a tenant-A reader saw tenant B's rows through it while the table hid them.
func TestP0MediaEvidenceViewHonorsTenantRLS(t *testing.T) {
	a, b := newP0Env(t), newP0Env(t)
	a.evidenceRow("me:" + a.tenant)
	b.evidenceRow("me:" + b.tenant)
	tx, err := a.db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }() // role, grants and setting all roll back
	for _, sql := range []string{
		`CREATE ROLE p010_usage_ro NOLOGIN`,
		`GRANT SELECT ON p0_media_evidence_v1, p0_media_sessions TO p010_usage_ro`,
		`SELECT set_config('app.current_tenant', '` + a.tenant + `', true)`,
		`SET LOCAL ROLE p010_usage_ro`,
	} {
		if _, err := tx.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, rel := range []string{"p0_media_sessions", "p0_media_evidence_v1"} {
		var own, foreign int
		if err := tx.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE tenant_id = $1), count(*) FILTER (WHERE tenant_id <> $1) FROM `+rel, a.tenant).
			Scan(&own, &foreign); err != nil {
			t.Fatal(err)
		}
		if own != 1 || foreign != 0 {
			t.Fatalf("%s as tenant A: own=%d foreign=%d, want 1 and 0", rel, own, foreign)
		}
	}
}

// F3: the last positive observation is stored per source, never moves backwards, and is
// exposed through the D3 read so a consumer can treat a stale value as unknown.
func TestP0MediaLastObservedOKIsMonotonicAndProjected(t *testing.T) {
	e := newP0Env(t)
	ctx := context.Background()
	id := e.evidenceRow("me:" + e.tenant)
	t0 := time.Now().UTC().Truncate(time.Microsecond)
	for _, step := range []struct {
		source string
		at     time.Time
	}{{domain.MediaSourceMedia, t0}, {domain.MediaSourceMedia, t0.Add(-time.Minute)}, {domain.MediaSourcePlatform, t0.Add(5 * time.Second)}} {
		if err := e.repo.MarkMediaObservedOK(ctx, id, step.source, step.at); err != nil {
			t.Fatal(err)
		}
	}
	ev, err := e.repo.GetMediaEvidence(ctx, e.tenant, "me:"+e.tenant)
	if err != nil {
		t.Fatal(err)
	}
	if ev.MediaLastOKAt == nil || !ev.MediaLastOKAt.Equal(t0) || ev.PlatformLastOKAt == nil || !ev.PlatformLastOKAt.Equal(t0.Add(5*time.Second)) {
		t.Fatalf("last ok media=%v platform=%v", ev.MediaLastOKAt, ev.PlatformLastOKAt)
	}
	if err := e.repo.MarkMediaObservedOK(ctx, id, "bogus", t0); err == nil {
		t.Fatal("unknown source accepted")
	}
}
