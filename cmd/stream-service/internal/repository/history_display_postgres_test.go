package repository

import (
	"context"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"testing"
	"time"
)

func TestHistoryDisplayTimeIgnoresFakeScheduleAtVietnamBoundary(t *testing.T) {
	e := newHistoryEnv(t)
	// Midnight in Vietnam, represented as an instant; both day boundaries are [from,to).
	from := time.Date(2026, 10, 22, 17, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	failed := e.session(t, "failed", "failed", nil, tp(from), to.Add(time.Hour))
	canceled := e.session(t, "canceled", "canceled", nil, nil, to.Add(time.Hour))
	e.terminal(t, canceled, "ended", "pre_live_cancel", "", "CANCELED", from)
	e.exec(t, `UPDATE stream_sessions SET created_at=$2 WHERE id=$1`, canceled, from)
	legacy := e.session(t, "legacy", "failed", nil, nil, to.Add(time.Hour))
	e.exec(t, `UPDATE stream_sessions SET created_at=$2 WHERE id=$1`, legacy, from)
	ended := e.session(t, "ended", "ended", tp(from.Add(-time.Minute)), tp(from), to)
	e.session(t, "outside", "ended", tp(from), tp(to), from)
	f := historyFilter(e.tenant, from, to)
	f.Limit = 1
	want := map[string]bool{failed: false, canceled: false, legacy: false, ended: false}
	for i := 0; i < 4; i++ {
		got, err := e.repo.ListHistory(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		if got.Summary.Sessions != 4 || len(got.Items) != 1 {
			t.Fatalf("summary/page %+v", got)
		}
		it := got.Items[0]
		seen, ok := want[it.ID]
		if !ok || seen || !it.SortAt.Equal(from) {
			t.Fatalf("duplicate/missing/false time %+v", it)
		}
		want[it.ID] = true
		kind := "failed"
		if it.ID == canceled {
			kind = "canceled"
		}
		if it.ID == ended {
			kind = "ended"
		}
		if it.TimeKind != kind {
			t.Fatalf("kind %+v", it)
		}
		f.Cursor, err = domain.DecodeHistoryCursor(got.NextCursor)
		if err != nil {
			t.Fatal(err)
		}
		if i < 3 && f.Cursor == nil {
			t.Fatal("missing cursor")
		}
		if i == 3 && got.NextCursor != "" {
			t.Fatal("extra page")
		}
	}
}
