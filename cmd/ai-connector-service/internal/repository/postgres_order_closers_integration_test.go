package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// "Who closed" (000118) against the same disposable PostgreSQL as the order tracking suite
// (scripts/test-order-tracking-postgres.sh). The repository runs as the restricted app role.

type closerStore interface {
	domain.OrderTrackingRepository
	domain.OrderCloserRepository
}

func closerSetup(t *testing.T) (*pgxpool.Pool, closerStore) {
	t.Helper()
	admin, repo := orderSetup(t)
	store, ok := repo.(closerStore)
	if !ok {
		t.Fatal("the Postgres order repository must implement the closer store")
	}
	return admin, store
}

func closerRecord(f orderFixture, codeID, source, author, name string, qty int) domain.OrderIntentRecord {
	rec := orderRecord(f, codeID, source, author, qty)
	rec.AuthorName = name
	rec.CommentURL = "https://www.facebook.com/page/videos/1/?comment_id=" + source
	rec.CommentText = "chốt " + source
	return rec
}

func listClosers(t *testing.T, repo closerStore, f orderFixture) domain.OrderClosersSnapshot {
	t.Helper()
	snap, err := repo.ListOrderClosers(context.Background(), f.tenant, f.session, 100, time.Now())
	if err != nil {
		t.Fatalf("list closers: %v", err)
	}
	return snap
}

func derefStr(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestOrderTrackingPostgresClosersIdempotentAndLatestQuantityWins(t *testing.T) {
	admin, repo := closerSetup(t)
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)

	first := closerRecord(f, ids["A01"], "c1", "1001", "Nguyễn Văn A", 2)
	mustRecord(t, repo, first)
	if out := mustRecord(t, repo, first); !out.Duplicate {
		t.Fatalf("redelivery of the same comment must be a no-op: %+v", out)
	}
	if out := mustRecord(t, repo, closerRecord(f, ids["A01"], "c2", "1001", "Nguyễn Văn A", 2)); out.Status != domain.OrderIntentRepeat {
		t.Fatalf("same person, same quantity is a repeat: %+v", out)
	}
	snap := listClosers(t, repo, f)
	if len(snap.Closers) != 1 || snap.Closers[0].Quantity != 2 || derefStr(snap.Closers[0].AuthorID) != "1001" ||
		derefStr(snap.Closers[0].AuthorName) != "Nguyễn Văn A" || snap.Closers[0].Code != "A01" || snap.Closers[0].ProductName == "" ||
		!strings.HasSuffix(derefStr(snap.Closers[0].CommentURL), "comment_id=c1") || snap.Closers[0].AuthorHidden {
		t.Fatalf("one row per person per code, first comment's link kept on a repeat: %+v", snap.Closers)
	}

	mustRecord(t, repo, closerRecord(f, ids["A01"], "c3", "1001", "Nguyễn Văn A", 3))
	mustRecord(t, repo, closerRecord(f, ids["B02"], "c4", "1001", "Nguyễn Văn A", 1))
	snap = listClosers(t, repo, f)
	if len(snap.Closers) != 2 || snap.Summary.Closings != 2 || snap.Summary.DistinctPeople != 1 || snap.Summary.QuantityTotal != 4 || snap.Summary.Hidden != 0 {
		t.Fatalf("latest quantity wins (3 + 1), same person across two codes: %+v %+v", snap.Closers, snap.Summary)
	}
	for _, c := range snap.Closers {
		if c.Code == "A01" && (c.Quantity != 3 || !strings.HasSuffix(derefStr(c.CommentURL), "comment_id=c3") || derefStr(c.CommentText) != "chốt c3") {
			t.Fatalf("a changed quantity takes the newest comment link and words: %+v", c)
		}
	}
	// Counting is unchanged by the closer store.
	if got := readOrders(t, repo, f); got.Session.KnownPeople != 1 || got.Session.RecordedQuantity != 4 {
		t.Fatalf("counts: %+v", got.Session)
	}
}

func TestOrderTrackingPostgresClosersKeepTheVideoOffsetOfTheNewestComment(t *testing.T) {
	admin, repo := closerSetup(t)
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)

	first, later, outOfRange := 24, 90, 172801
	rec := closerRecord(f, ids["A01"], "v1", "3001", "Lan", 2)
	rec.VideoOffsetSeconds = &first
	mustRecord(t, repo, rec)
	if got := listClosers(t, repo, f).Closers[0].VideoOffsetSeconds; got == nil || *got != 24 {
		t.Fatalf("the video time of the closing comment is stored: %v", got)
	}

	rec = closerRecord(f, ids["A01"], "v2", "3001", "Lan", 3)
	rec.VideoOffsetSeconds = &later
	mustRecord(t, repo, rec)
	if got := listClosers(t, repo, f).Closers[0].VideoOffsetSeconds; got == nil || *got != 90 {
		t.Fatalf("a changed quantity takes the newest comment's video time with its words: %v", got)
	}

	bad := closerRecord(f, ids["B02"], "v3", "3002", "Minh", 1)
	bad.VideoOffsetSeconds = &outOfRange
	mustRecord(t, repo, bad)
	for _, c := range listClosers(t, repo, f).Closers {
		if c.Code == "B02" && c.VideoOffsetSeconds != nil {
			t.Fatalf("an out-of-range time is stored as NULL, never rejected: %v", *c.VideoOffsetSeconds)
		}
	}
	if got := readOrders(t, repo, f); got.Session.KnownPeople != 2 {
		t.Fatalf("a bad video time must not stop the order being counted: %+v", got.Session)
	}
}

func TestOrderTrackingPostgresClosersSanitizeAndNeverBlockCounting(t *testing.T) {
	admin, repo := closerSetup(t)
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)

	rec := closerRecord(f, ids["A01"], "s1", "2002", strings.Repeat("Đ", 400), 1)
	rec.CommentURL = "https://evil.example/phish"
	rec.CommentText = "  chốt A01\n\n  hai  " + strings.Repeat("x", 600)
	mustRecord(t, repo, rec)
	snap := listClosers(t, repo, f)
	if len(snap.Closers) != 1 || snap.Closers[0].CommentURL != nil || len([]rune(derefStr(snap.Closers[0].AuthorName))) != 256 {
		t.Fatalf("foreign link dropped, name bounded to 256 runes: %+v", snap.Closers)
	}
	if text := derefStr(snap.Closers[0].CommentText); !strings.HasPrefix(text, "chốt A01 hai xxx") || len([]rune(text)) != 500 {
		t.Fatalf("comment words are single-spaced and bounded to 500 runes: %q", text)
	}
	// A malformed author id is treated as hidden: nothing of it is stored.
	bad := closerRecord(f, ids["A01"], "s2", "<script>", "X", 1)
	mustRecord(t, repo, bad)
	if snap = listClosers(t, repo, f); snap.Summary.Hidden != 1 {
		t.Fatalf("malformed id must be stored as hidden: %+v", snap.Summary)
	}

	// A closer insert that the database refuses (platform longer than varchar(16)) must roll back only the closer
	// row: the count is recorded, the transaction commits and the error is reported separately.
	boom := closerRecord(f, ids["B02"], "s3", "3003", "Mai", 2)
	boom.Platform = strings.Repeat("p", 40)
	out := mustRecord(t, repo, boom)
	if out.Status != domain.OrderIntentRecorded || out.CloserErr == nil {
		t.Fatalf("count must succeed and CloserErr must be set: %+v", out)
	}
	if got := readOrders(t, repo, f); got.Session.RecordedComments != 3 || got.PerCode[1].RecordedQuantity != 2 {
		t.Fatalf("the count must be committed despite the closer failure: %+v", got.Session)
	}
	if snap = listClosers(t, repo, f); snap.Summary.Closings != 2 {
		t.Fatalf("no closer row for the refused insert: %+v", snap.Summary)
	}
}

func TestOrderTrackingPostgresClosersHiddenAuthorAndRate(t *testing.T) {
	admin, repo := closerSetup(t)
	f := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	setOrderSessionStatus(t, admin, f, "live", 0)

	mustRecord(t, repo, closerRecord(f, ids["A01"], "k1", "4004", "Lan", 1))
	for _, source := range []string{"h1", "h2", "h3"} {
		hidden := closerRecord(f, ids["A01"], source, "facebook-hidden:"+source, "Should not be kept", 1)
		hidden.Hidden = true
		mustRecord(t, repo, hidden)
	}
	snap := listClosers(t, repo, f)
	if snap.Summary.Closings != 4 || snap.Summary.Hidden != 3 || snap.Summary.DistinctPeople != 1 || snap.Summary.HiddenRate != 0.75 {
		t.Fatalf("a hidden commenter is one row per comment and drives the hidden rate: %+v", snap.Summary)
	}
	hiddenSeen := 0
	for _, c := range snap.Closers {
		if c.AuthorHidden {
			hiddenSeen++
			if c.AuthorID != nil || c.AuthorName != nil {
				t.Fatalf("hidden author must carry no id or name: %+v", c)
			}
		}
	}
	if hiddenSeen != 3 {
		t.Fatalf("hidden rows = %d", hiddenSeen)
	}
	// A hidden redelivery stays one row.
	again := closerRecord(f, ids["A01"], "h1", "facebook-hidden:h1", "", 1)
	again.Hidden = true
	if out := mustRecord(t, repo, again); !out.Duplicate {
		t.Fatalf("hidden redelivery must dedupe: %+v", out)
	}
	if got := listClosers(t, repo, f); got.Summary.Closings != 4 {
		t.Fatalf("closings = %d", got.Summary.Closings)
	}
}

func TestOrderTrackingPostgresClosersRowLevelSecurityIsolatesTenants(t *testing.T) {
	admin, repo := closerSetup(t)
	ctx := context.Background()
	a := seedOrderSession(t, admin, "")
	b := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, a)
	setOrderSessionStatus(t, admin, a, "live", 0)
	mustRecord(t, repo, closerRecord(a, ids["A01"], "r1", "5005", "Hoa", 1))

	if _, err := repo.ListOrderClosers(ctx, b.tenant, a.session, 10, time.Now()); !errors.Is(err, domain.ErrOrderTrackingSessionNotFound) {
		t.Fatalf("tenant B must not list tenant A's session: %v", err)
	}
	if n, err := repo.DeleteOrderClosers(ctx, b.tenant, a.session, ""); err != nil || n != 0 {
		t.Fatalf("tenant B delete must touch nothing: %d %v", n, err)
	}
	app := orderPool(t, "LIVENTO_ORDER_TEST_APP_DATABASE_URL")
	for _, tenant := range []string{"", b.tenant} {
		tx, err := app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true)`, tenant); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM order_intent_closers WHERE session_id = $1`, a.session).Scan(&n); err != nil || n != 0 {
			t.Fatalf("tenant %q sees %d closer rows of A (err=%v)", tenant, n, err)
		}
		tag, err := tx.Exec(ctx, `DELETE FROM order_intent_closers WHERE session_id = $1`, a.session)
		if err != nil || tag.RowsAffected() != 0 {
			t.Fatalf("tenant %q deleted live rows of A: %v %v", tenant, tag.RowsAffected(), err)
		}
		_, err = tx.Exec(ctx, `INSERT INTO order_intent_closers (tenant_id, session_id, code_id, closer_key, platform, author_hidden, quantity, closed_at, expires_at)
			VALUES ($1, $2, $3, 'a:evil', 'facebook', true, 1, now(), now() + interval '1 day')`, a.tenant, a.session, ids["A01"])
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Fatalf("tenant %q: RLS WITH CHECK must refuse a closer row of another tenant, got %v", tenant, err)
		}
		_ = tx.Rollback(ctx)
	}
	var live int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM order_intent_closers WHERE session_id = $1`, a.session).Scan(&live); err != nil || live != 1 {
		t.Fatalf("tenant A's row must survive: %d %v", live, err)
	}
	if n, err := repo.DeleteOrderClosers(ctx, a.tenant, a.session, "9999"); err != nil || n != 0 {
		t.Fatalf("another author id must delete nothing: %d %v", n, err)
	}
}

func TestOrderTrackingPostgresClosersRetentionPurgeAndDeletion(t *testing.T) {
	admin, repo := closerSetup(t)
	ctx := context.Background()
	f := seedOrderSession(t, admin, "")
	other := seedOrderSession(t, admin, "")
	ids := enableOrders(t, repo, f)
	oids := enableOrders(t, repo, other)
	setOrderSessionStatus(t, admin, f, "live", 0)
	setOrderSessionStatus(t, admin, other, "live", 0)
	for i, author := range []string{"6001", "6002", "6003", "6004"} {
		mustRecord(t, repo, closerRecord(f, ids["A01"], "p"+author, author, "N"+author, i%3+1))
	}
	mustRecord(t, repo, closerRecord(other, oids["A01"], "po1", "6001", "Other shop", 1))
	// 90 days pass for three of f's rows; one of f's rows and the other tenant's row stay live.
	orderExec(t, admin, `UPDATE order_intent_closers SET expires_at = now() - interval '1 hour' WHERE session_id = $1 AND author_id <> '6004'`, f.session)

	if snap := listClosers(t, repo, f); snap.Summary.Closings != 1 || len(snap.Closers) != 1 {
		t.Fatalf("expired rows must be invisible to the API even before the purge: %+v", snap.Summary)
	}
	// Bounded batches across tenants as the restricted role.
	for _, want := range []int64{2, 1, 0} {
		n, err := repo.SweepOrderClosers(ctx, time.Now(), 2)
		if err != nil || n != want {
			t.Fatalf("purge batch: got %d want %d err=%v", n, want, err)
		}
	}
	var remaining int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM order_intent_closers WHERE session_id IN ($1, $2)`, f.session, other.session).Scan(&remaining); err != nil || remaining != 2 {
		t.Fatalf("only the live rows remain: %d %v", remaining, err)
	}
	// A future "now" from the caller cannot purge live rows: the database clock decides.
	if n, err := repo.SweepOrderClosers(ctx, time.Now().Add(200*24*time.Hour), 10); err != nil || n != 0 {
		t.Fatalf("a caller-supplied future time must not purge live rows: %d %v", n, err)
	}

	// Deletion on request: one author, then the whole session; the other tenant is untouched; counts stay.
	mustRecord(t, repo, closerRecord(f, ids["B02"], "pb", "6005", "N6005", 1))
	if n, err := repo.DeleteOrderClosers(ctx, f.tenant, f.session, "6005"); err != nil || n != 1 {
		t.Fatalf("delete one author: %d %v", n, err)
	}
	if n, err := repo.DeleteOrderClosers(ctx, f.tenant, f.session, ""); err != nil || n != 1 {
		t.Fatalf("delete the session: %d %v", n, err)
	}
	if got := listClosers(t, repo, f); got.Summary.Closings != 0 {
		t.Fatalf("session closers must be gone: %+v", got.Summary)
	}
	if got := listClosers(t, repo, other); got.Summary.Closings != 1 {
		t.Fatalf("the other tenant's closer must stay: %+v", got.Summary)
	}
	if got := readOrders(t, repo, f); got.Session.RecordedComments != 5 {
		t.Fatalf("erasing identities must not change the counts: %+v", got.Session)
	}
}
