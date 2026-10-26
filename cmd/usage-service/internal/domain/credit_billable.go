package domain

import (
	"sort"
	"time"
)

// BillableWindows is the complement of unusable/unknown intervals, in milliseconds.
func BillableWindows(start, end time.Time, excluded []LiveCreditInterval) []LiveCreditWindow {
	start = start.Truncate(time.Millisecond)
	end = end.Truncate(time.Millisecond)
	ivs := append([]LiveCreditInterval(nil), excluded...)
	sort.Slice(ivs, func(i, j int) bool { return ivs[i].Start.Before(ivs[j].Start) })
	cursor := start
	var out []LiveCreditWindow
	for _, iv := range ivs {
		a, b := iv.Start.Truncate(time.Millisecond), end
		if iv.End != nil && iv.End.Before(end) {
			b = iv.End.Truncate(time.Millisecond)
		}
		if !b.After(a) || !b.After(start) || !a.Before(end) {
			continue
		}
		if a.After(end) {
			a = end
		}
		if a.After(cursor) {
			out = append(out, LiveCreditWindow{cursor, a})
		}
		if b.After(cursor) {
			cursor = b
		}
	}
	if cursor.Before(end) {
		out = append(out, LiveCreditWindow{cursor, end})
	}
	return out
}
