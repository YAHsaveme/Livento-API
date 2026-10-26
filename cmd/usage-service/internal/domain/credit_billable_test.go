package domain

import (
	"testing"
	"time"
)

func TestCreditWindowsMatchBillableDurationAcrossOverlaps(t *testing.T) {
	at := func(ms int64) time.Time { return time.UnixMilli(ms) }
	end := at(10000)
	a, b, c := at(4000), at(6000), at(8000)
	excluded := []LiveCreditInterval{{Start: at(1000), End: &a}, {Start: at(3000), End: &b}, {Start: at(7000), End: &c}}
	// Invalid/reversed evidence windows contribute no excluded time.
	excluded = append(excluded, LiveCreditInterval{Start: at(9000), End: &a})
	windows := BillableWindows(at(0), end, excluded)
	if len(windows) != 3 {
		t.Fatalf("windows: %+v", windows)
	}
	var sum int64
	for _, w := range windows {
		sum += w.End.Sub(w.Start).Milliseconds()
	}
	if sum != 4000 || sum != accrued(at(0), end, excluded) {
		t.Fatalf("wrong billable time: %d", sum)
	}
}
