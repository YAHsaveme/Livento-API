package domain

import (
	"testing"
	"time"
)

// UNKNOWN media/platform time (missing health evidence is never proof of billable health): the
// charge subtracts time not covered by an ok observation within the staleness horizon; the
// enforcement upper bound never does.
func TestBillableUnknownHealthWindows(t *testing.T) {
	ok := func(sec int) *time.Time { v := at(sec); return &v }
	policy := LiveCreditPolicy{BillingStartEnabled: true, ReconciliationWait: 10 * time.Minute, HealthStaleness: 60 * time.Second}
	off := policy
	off.HealthStaleness = 0
	withOK := func(media, platform *time.Time, ivs ...LiveCreditInterval) *LiveCreditMedia {
		m := &LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: at(10), Unusable: ivs}
		m.MediaLastOKAt, m.PlatformLastOKAt = media, platform
		return m
	}
	// session [10,110), start corroborated, ended by the terminal at 110
	cases := []struct {
		name         string
		policy       LiveCreditPolicy
		m            *LiveCreditMedia
		lower, upper int64
	}{
		{"observation exactly at the horizon edge: fully covered", policy, withOK(ok(50), ok(50)), ms(100), ms(100)},
		{"observation 1 s outside the horizon: that second is unknown", policy, withOK(ok(49), ok(49)), ms(99), ms(100)},
		{"stale observation: the tail after last_ok+horizon is unknown", policy, withOK(ok(20), ok(20)), ms(70), ms(100)},
		{"no observation at all: everything unknown, nothing charged", policy, withOK(nil, nil), 0, ms(100)},
		{"only one source observed: the other is unknown throughout", policy, withOK(ok(110), nil), 0, ms(100)},
		{"the staler of the two sources decides", policy, withOK(ok(110), ok(40)), ms(90), ms(100)},
		{"observation after an unusable interval: only the interval is subtracted", policy, withOK(ok(110), ok(110), iv(40, 60)), ms(80), ms(80)},
		{"unknown tail overlapping an unusable interval is counted once", policy, withOK(ok(30), ok(30), iv(80, 100)), ms(70), ms(80)},
		{"staleness 0 disables the subtraction", off, withOK(nil, nil), ms(100), ms(100)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Billable(BillableInput{Evidence: live().terminal(110, "normal_end").ev, Media: c.m, Now: at(900), Policy: c.policy})
			if got.LowerMS != c.lower || got.UpperMS != c.upper {
				t.Fatalf("lower/upper = %d/%d, want %d/%d", got.LowerMS, got.UpperMS, c.lower, c.upper)
			}
		})
	}
}

// A later observation proves health that had been subtracted: the charge only grows (through the
// cumulative settlement that is a usage debit, never a rewrite); the upper bound never moved.
func TestBillableLateObservationOnlyAddsChargeableTime(t *testing.T) {
	policy := LiveCreditPolicy{BillingStartEnabled: true, ReconciliationWait: 10 * time.Minute, HealthStaleness: 60 * time.Second}
	tl := live() // open session, now = 100
	at100 := func(lastOK int) BillableResult {
		v := at(lastOK)
		m := &LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: at(10), MediaLastOKAt: &v, PlatformLastOKAt: &v}
		return Billable(BillableInput{Evidence: tl.ev, Media: m, Now: at(100), Policy: policy})
	}
	stale, fresh := at100(20), at100(100)
	if stale.LowerMS != ms(70) || fresh.LowerMS != ms(90) || fresh.UpperMS != ms(90) || stale.UpperMS != ms(90) {
		t.Fatalf("stale=%+v fresh=%+v", stale, fresh)
	}
}
