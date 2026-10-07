package usecase_test

import (
	"fmt"
	"testing"
)

func TestUnusedExpiredLeaseDoesNotSuppressReplacementBroadcastBilling(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	e.grant(s.TenantID, 1_000_000, "grant")
	if d := chainLease(t, e, s, "unused"); !d.Granted {
		t.Fatal(d)
	}
	e.setNow(70)
	if d := chainLease(t, e, s, "replacement"); !d.Granted {
		t.Fatal(d)
	}
	e.mediaFor(s, 80, "replacement-media")
	e.emit(s.LiveCreditIdentity, e.phase("warming", 1, 75), "processed", true)
	e.emit(s.LiveCreditIdentity, e.broadcast(2, 80, "replacement-media"), "processed", true)
	e.setNow(100)
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(20) {
		t.Fatalf("replacement broadcast charge=%d want=%d", got, ms(20))
	}
	if got := billedMS(e, s); got != ms(20) {
		t.Fatalf("meter=%d", got)
	}
	if d := chainLease(t, e, s, "renew-live"); !d.Granted {
		t.Fatal(d)
	}
	e.setNow(120)
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(40) {
		t.Fatalf("renewed broadcast charge=%d want=%d", got, ms(40))
	}
	e.pass()
	if got := net(e.ledger(s.LiveCreditIdentity)); got != ms(40) {
		t.Fatalf("duplicate settlement changed charge=%d", got)
	}
}

func TestReplacementLeaseSelectsOnlyTheBroadcastChain(t *testing.T) {
	for _, tc := range []struct {
		name         string
		replacements []int
		start        int
		want         int64
	}{
		{"broadcast in gap", []int{70}, 65, 0},
		{"broadcast at replacement start", []int{70}, 70, ms(60)},
		{"multiple unused chains", []int{70, 150}, 160, ms(50)},
		{"later chain cannot extend actual broadcast", []int{70, 150}, 80, ms(50)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLCEnv(t, nil)
			s := e.seedSession()
			e.grant(s.TenantID, 1_000_000, "grant")
			chainLease(t, e, s, "unused")
			for i, sec := range tc.replacements {
				e.setNow(sec)
				chainLease(t, e, s, fmt.Sprintf("replacement-%d", i))
			}
			e.mediaFor(s, tc.start, "media")
			e.emit(s.LiveCreditIdentity, e.phase("warming", 1, tc.start-5), "processed", true)
			e.emit(s.LiveCreditIdentity, e.broadcast(2, tc.start, "media"), "processed", true)
			e.setNow(1000)
			e.pass()
			if got := net(e.ledger(s.LiveCreditIdentity)); got != tc.want {
				t.Fatalf("charge=%d want=%d", got, tc.want)
			}
			e.pass()
			if got := net(e.ledger(s.LiveCreditIdentity)); got != tc.want {
				t.Fatalf("duplicate settlement=%d want=%d", got, tc.want)
			}
		})
	}
}
