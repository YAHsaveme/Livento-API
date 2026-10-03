package domain

import (
	"math/rand"
	"testing"
	"time"
)

func oks(secs ...int) []time.Time {
	out := make([]time.Time, 0, len(secs))
	for _, s := range secs {
		out = append(out, at(s))
	}
	return out
}

// UNKNOWN media/platform time (missing health evidence is never proof of billable health): the
// charge subtracts time not covered by an ok observation within the staleness horizon, where
// coverage is the union of [ok, ok+horizon] over every sampled observation; the enforcement upper
// bound never does.
func TestBillableUnknownHealthWindows(t *testing.T) {
	policy := LiveCreditPolicy{BillingStartEnabled: true, ReconciliationWait: 10 * time.Minute, HealthStaleness: 60 * time.Second}
	off := policy
	off.HealthStaleness = 0
	withOK := func(media, platform []time.Time, ivs ...LiveCreditInterval) *LiveCreditMedia {
		return &LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: at(10), Unusable: ivs, MediaOKAt: media, PlatformOKAt: platform}
	}
	// session [10,110), start corroborated, ended by the terminal at 110
	cases := []struct {
		name         string
		policy       LiveCreditPolicy
		m            *LiveCreditMedia
		lower, upper int64
	}{
		{"observations every 50 s cover everything", policy, withOK(oks(10, 60, 110), oks(10, 60, 110)), ms(100), ms(100)},
		{"observations exactly one horizon apart are contiguous", policy, withOK(oks(10, 70), oks(10, 70)), ms(100), ms(100)},
		{"one second beyond the horizon: that second is unknown", policy, withOK(oks(10, 71), oks(10, 71)), ms(99), ms(100)},
		{"a single early observation: both the head and the tail are unknown", policy, withOK(oks(20), oks(20)), ms(60), ms(100)},
		{"no observation at all: everything unknown, nothing charged", policy, withOK(nil, nil), 0, ms(100)},
		{"only one source observed: the other is unknown throughout", policy, withOK(oks(10, 60, 110), nil), 0, ms(100)},
		{"the staler of the two sources decides", policy, withOK(oks(10, 60, 110), oks(10)), ms(60), ms(100)},
		{"covered time with an unusable interval: only the interval is subtracted", policy, withOK(oks(10, 60), oks(10, 60), iv(40, 60)), ms(80), ms(80)},
		{"unknown tail overlapping an unusable interval is counted once", policy, withOK(oks(10), oks(10), iv(80, 100)), ms(60), ms(80)},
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

// A fresh observation never makes the time before it chargeable: observations at 10 and 300 with a
// 60 s horizon cover [10,70] and [300,360] only.
func TestBillableFreshObservationDoesNotCoverTheGapBehindIt(t *testing.T) {
	policy := LiveCreditPolicy{BillingStartEnabled: true, ReconciliationWait: 10 * time.Minute, HealthStaleness: 60 * time.Second}
	m := &LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: at(10), MediaOKAt: oks(10, 300), PlatformOKAt: oks(10, 300)}
	got := Billable(BillableInput{Evidence: live().terminal(310, "normal_end").ev, Media: m, Now: at(900), Policy: policy})
	if got.LowerMS != ms(60+10) || got.UpperMS != ms(300) {
		t.Fatalf("lower/upper = %d/%d, want %d/%d", got.LowerMS, got.UpperMS, ms(70), ms(300))
	}
}

// A later sample only adds the time its own window covers, never the gap behind it, and the upper
// bound never moves.
func TestBillableLaterSampleOnlyAddsItsOwnWindow(t *testing.T) {
	policy := LiveCreditPolicy{BillingStartEnabled: true, ReconciliationWait: 10 * time.Minute, HealthStaleness: 60 * time.Second}
	tl := live() // open session, now = 100
	at100 := func(obs ...int) BillableResult {
		m := &LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: at(10), MediaOKAt: oks(obs...), PlatformOKAt: oks(obs...)}
		return Billable(BillableInput{Evidence: tl.ev, Media: m, Now: at(100), Policy: policy})
	}
	first, later := at100(10), at100(10, 90)
	if first.LowerMS != ms(60) || later.LowerMS != ms(70) || first.UpperMS != ms(90) || later.UpperMS != ms(90) {
		t.Fatalf("first=%+v later=%+v", first, later)
	}
}

// Whatever was sampled, one more observation can only add chargeable time, and the charge never
// exceeds the upper bound: a missed intermediate sample can only make the charge lower.
func TestBillableMoreObservationsNeverLowerTheCharge(t *testing.T) {
	policy := LiveCreditPolicy{BillingStartEnabled: true, ReconciliationWait: 10 * time.Minute, HealthStaleness: 60 * time.Second}
	r := rand.New(rand.NewSource(7))
	for n := 0; n < 500; n++ {
		var all []int
		for i, k := 0, r.Intn(8); i < k; i++ {
			all = append(all, r.Intn(200))
		}
		sub := all[:len(all)/2]
		calc := func(obs []int) BillableResult {
			m := &LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: at(10), MediaOKAt: oks(obs...), PlatformOKAt: oks(obs...)}
			return Billable(BillableInput{Evidence: live().terminal(150, "normal_end").ev, Media: m, Now: at(900), Policy: policy})
		}
		few, many := calc(sub), calc(all)
		if few.LowerMS > many.LowerMS || many.LowerMS > many.UpperMS || few.UpperMS != many.UpperMS {
			t.Fatalf("obs %v vs %v: %+v %+v", sub, all, few, many)
		}
	}
}
