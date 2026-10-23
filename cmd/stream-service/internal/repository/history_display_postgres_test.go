package repository

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// The keyset clock is created_at: a fake schedule never moves a session, and it does
// not change when a live session ends. display_at/time_kind only label the row.
func TestHistoryDisplayTimeIgnoresFakeScheduleAtVietnamBoundary(t *testing.T) {
	e := newHistoryEnv(t)
	from := time.Date(2026, 10, 22, 17, 0, 0, 0, time.UTC) // midnight +07:00
	to := from.Add(24 * time.Hour)
	setCreated := func(id string, at time.Time) {
		e.exec(t, `UPDATE stream_sessions SET created_at=$2 WHERE id=$1`, id, at)
	}

	// Failed before live: fake schedule is next day, created 12:20 VN.
	failed := e.session(t, "failed", "failed", nil, nil, to.Add(time.Hour))
	setCreated(failed, from.Add(5*time.Hour+20*time.Minute))
	// Success created 12:28 VN, started 12:33, ended the next local day (display_at moves, order does not).
	ok := e.session(t, "ok", "ended", tp(from.Add(5*time.Hour+33*time.Minute)), tp(to.Add(time.Hour)), from)
	setCreated(ok, from.Add(5*time.Hour+28*time.Minute))
	atStart := e.session(t, "start-boundary", "ended", tp(from), tp(from.Add(time.Minute)), from)
	e.session(t, "before", "ended", tp(from.Add(-time.Second)), tp(from.Add(time.Hour)), from)
	e.session(t, "at-to", "ended", tp(to), tp(to.Add(time.Hour)), from)

	f := historyFilter(e.tenant, from, to)
	f.Limit = 1
	want := []string{ok, failed, atStart} // newest sort key first
	for i, id := range want {
		got, err := e.repo.ListHistory(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		if got.Summary.Sessions != 3 || len(got.Items) != 1 || got.Items[0].ID != id {
			t.Fatalf("page %d want %s got %+v", i, id, got.Items)
		}
		it := got.Items[0]
		if id == ok && (it.TimeKind != "ended" || !it.DisplayAt.Equal(to.Add(time.Hour))) {
			t.Fatalf("label clock %+v", it)
		}
		if id == failed && (it.TimeKind != "failed" || !it.DisplayAt.Equal(from.Add(5*time.Hour+20*time.Minute))) {
			t.Fatalf("failed label %+v", it)
		}
		if f.Cursor, err = domain.DecodeHistoryCursor(got.NextCursor); err != nil {
			t.Fatal(err)
		}
		if (i < 2) != (f.Cursor != nil) {
			t.Fatalf("cursor presence at %d", i)
		}
	}
}

func TestHistoryLiveEndingBetweenPagesNeitherLosesNorDuplicates(t *testing.T) {
	e := newHistoryEnv(t)
	day := time.Date(2026, 10, 22, 17, 0, 0, 0, time.UTC)
	a := e.session(t, "a", "live", tp(day.Add(2*time.Hour)), nil, day)
	b := e.session(t, "b", "ended", tp(day.Add(3*time.Hour)), tp(day.Add(4*time.Hour)), day)
	c := e.session(t, "c", "ended", tp(day.Add(4*time.Hour)), tp(day.Add(5*time.Hour)), day)
	d := e.session(t, "d", "scheduled", nil, nil, day.Add(30*time.Hour))
	e.exec(t, `UPDATE stream_sessions SET created_at=$2 WHERE id=$1`, d, day.Add(time.Hour))
	f := historyFilter(e.tenant, day, day.Add(24*time.Hour))
	f.Limit = 1
	var got []string
	for i := 0; i < 4; i++ {
		r, err := e.repo.ListHistory(context.Background(), f)
		if err != nil || len(r.Items) != 1 {
			t.Fatalf("%d %v %+v", i, err, r)
		}
		got = append(got, r.Items[0].ID)
		if i == 0 { // a live session ends and a scheduled one goes live between the pages
			e.exec(t, `UPDATE stream_sessions SET status='ended', actual_end_at=$2 WHERE id=$1`, a, day.Add(10*time.Hour))
			e.exec(t, `UPDATE stream_sessions SET status='live', actual_start_at=$2 WHERE id=$1`, d, day.Add(11*time.Hour))
		}
		f.Cursor, _ = domain.DecodeHistoryCursor(r.NextCursor)
	}
	if got[0] != c || got[1] != b || got[2] != a || got[3] != d {
		t.Fatalf("order/loss %v", got)
	}
}
