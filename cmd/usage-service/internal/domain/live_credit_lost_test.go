package domain

import (
	"testing"
	"time"
)

// P0-FB-020 / 018 D1: an identity the API supervisor declared lost is charged only to its last
// positive liveness. These reuse the shared timeline helpers of live_credit_test.go.

func TestBillableLostRuntimeStopsAtTheLastLiveness(t *testing.T) {
	lostAt := func(sec int) *time.Time { v := at(sec); return &v }
	zero := time.Time{}
	cases := []struct {
		name      string
		tl        *lcTimeline
		media     *LiveCreditMedia
		lease     *time.Time
		lost      *time.Time
		nowSec    int
		lower     int64
		upper     int64
		end       string
		audits    []string
		finalized bool
		closed    bool
	}{
		{name: "an open session declared lost is charged to the last liveness, not to now",
			tl: live(), media: media(10, "me-1"), lost: lostAt(70), nowSec: 900,
			lower: ms(60), upper: ms(60), end: LiveCreditEndRuntimeLost, finalized: true, closed: true},
		{name: "not declared lost: unchanged (accrues to now)",
			tl: live(), media: media(10, "me-1"), nowSec: 900, lower: ms(890), upper: ms(890), end: LiveCreditEndOpen},
		{name: "no liveness ever evidenced: nothing is proven billable, audited as end not after start",
			tl: live(), media: media(10, "me-1"), lost: &zero, nowSec: 900,
			lower: 0, upper: 0, end: LiveCreditEndRuntimeLost, audits: []string{LiveCreditAuditEndBefore}, finalized: true, closed: true},
		{name: "an evidenced end before the last liveness wins",
			tl: live().phase("ending", 50), media: media(10, "me-1"), lost: lostAt(120), nowSec: 900,
			lower: ms(40), upper: ms(40), end: LiveCreditEndEnding, finalized: true, closed: true},
		{name: "liveness before the lease limit wins over the lease",
			tl: live(), media: media(10, "me-1"), lease: lostAt(300), lost: lostAt(100), nowSec: 900,
			lower: ms(90), upper: ms(90), end: LiveCreditEndRuntimeLost, finalized: true, closed: true},
		{name: "the lease limit before the last liveness wins over the liveness",
			tl: live(), media: media(10, "me-1"), lease: lostAt(60), lost: lostAt(100), nowSec: 900,
			lower: ms(50), upper: ms(50), end: LiveCreditEndLeaseExpired, finalized: true, closed: true},
		{name: "unusable time inside the charged window is still subtracted",
			tl: live().unusable("ui:u1", 30, 50, "runtime"), media: media(10, "me-1"), lost: lostAt(100), nowSec: 900,
			lower: ms(70), upper: ms(70), end: LiveCreditEndRuntimeLost, finalized: true, closed: true},
		{name: "a declared-lost session the clock has not reached yet is still open",
			tl: live(), media: media(10, "me-1"), lost: lostAt(500), nowSec: 100,
			lower: ms(90), upper: ms(90), end: LiveCreditEndOpen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Billable(BillableInput{Evidence: tc.tl.ev, Media: tc.media, LeaseLimit: tc.lease, LostAt: tc.lost, Now: at(tc.nowSec), Policy: gateOn})
			if got.LowerMS != tc.lower || got.UpperMS != tc.upper || got.EndReason != tc.end || got.Finalized != tc.finalized || got.Closed != tc.closed {
				t.Fatalf("got %+v, want lower %d upper %d end %s finalized %v closed %v", got, tc.lower, tc.upper, tc.end, tc.finalized, tc.closed)
			}
			if len(got.Audits) != len(tc.audits) {
				t.Fatalf("audits = %v, want %v", got.Audits, tc.audits)
			}
			for i := range tc.audits {
				if got.Audits[i] != tc.audits[i] {
					t.Fatalf("audits = %v, want %v", got.Audits, tc.audits)
				}
			}
		})
	}
}

func TestBillableLostNeverChargesMoreThanNotLost(t *testing.T) {
	// A property over a few shapes: declaring a Runtime lost can only reduce what is charged.
	for _, lostSec := range []int{0, 10, 40, 100, 800} {
		for _, nowSec := range []int{50, 200, 900} {
			lost := at(lostSec)
			base := Billable(BillableInput{Evidence: live().ev, Media: media(10, "me-1"), Now: at(nowSec), Policy: gateOn})
			with := Billable(BillableInput{Evidence: live().ev, Media: media(10, "me-1"), LostAt: &lost, Now: at(nowSec), Policy: gateOn})
			if with.LowerMS > base.LowerMS || with.UpperMS > base.UpperMS {
				t.Fatalf("lost=%d now=%d: lost %+v exceeds base %+v", lostSec, nowSec, with, base)
			}
		}
	}
}
