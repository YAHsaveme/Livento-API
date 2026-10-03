package domain

import (
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"
)

var lcT0 = time.Date(2026, 10, 2, 3, 0, 0, 0, time.UTC)

func at(sec int) time.Time { return lcT0.Add(time.Duration(sec) * time.Second) }
func ms(sec int) int64     { return int64(sec) * 1000 }

type lcTimeline struct {
	ev  []LiveCreditEvidence
	seq int64
}

func (l *lcTimeline) add(kind, intervalKind, intervalID, boundary string, sec int, mut func(*LiveCreditEvidence)) *lcTimeline {
	l.seq++
	e := LiveCreditEvidence{Kind: kind, IntervalKind: intervalKind, IntervalID: intervalID, Boundary: boundary,
		UsageSequence: l.seq, OccurredAt: at(sec), HealthSource: "runtime"}
	if mut != nil {
		mut(&e)
	}
	l.ev = append(l.ev, e)
	return l
}
func (l *lcTimeline) phase(name string, sec int) *lcTimeline {
	return l.add(LiveCreditKindPhaseChanged, "phase:"+name, "ui:phase-"+name, "start", sec, nil)
}
func (l *lcTimeline) broadcast(sec int, mediaID string) *lcTimeline {
	return l.add(LiveCreditKindFirstBroadcast, "ai_live", "ui:ai-live", "start", sec, func(e *LiveCreditEvidence) { e.MediaEvidenceID = mediaID })
}
func (l *lcTimeline) unusable(id string, from, to int, source string) *lcTimeline {
	l.add(LiveCreditKindUnusableStart, "unusable", id, "start", from, func(e *LiveCreditEvidence) { e.HealthSource = source })
	if to >= 0 {
		l.add(LiveCreditKindUnusableEnd, "unusable", id, "end", to, func(e *LiveCreditEvidence) { e.HealthSource = source })
	}
	return l
}
func (l *lcTimeline) hold(id string, from, to int) *lcTimeline {
	l.add(LiveCreditKindHoldStart, "hold", id, "start", from, nil)
	return l.add(LiveCreditKindHoldEnd, "hold", id, "end", to, nil)
}
func (l *lcTimeline) terminal(sec int, reason string) *lcTimeline {
	return l.add(LiveCreditKindTerminal, "terminal", "ui:terminal", "point", sec, func(e *LiveCreditEvidence) { e.ReasonCode = reason })
}

func media(firstSec int, id string, unusable ...LiveCreditInterval) *LiveCreditMedia {
	return &LiveCreditMedia{MediaEvidenceID: id, FirstBroadcastAt: at(firstSec), Unusable: unusable}
}
func iv(from, to int) LiveCreditInterval {
	t := at(to)
	if to < 0 {
		return LiveCreditInterval{Start: at(from)}
	}
	return LiveCreditInterval{Start: at(from), End: &t}
}

var gateOn = LiveCreditPolicy{BillingStartEnabled: true, ReconciliationWait: 10 * time.Minute}

func live() *lcTimeline { return (&lcTimeline{}).phase("warming", 0).broadcast(10, "me-1") }

func TestBillable(t *testing.T) {
	lease := func(sec int) *time.Time { v := at(sec); return &v }
	cases := []struct {
		name      string
		tl        *lcTimeline
		media     *LiveCreditMedia
		lease     *time.Time
		nowSec    int
		policy    LiveCreditPolicy
		lower     int64
		upper     int64
		end       string
		audits    []string
		finalized bool
	}{
		{name: "setup time is free: warming only, never broadcast",
			tl: (&lcTimeline{}).phase("warming", 0), nowSec: 500, policy: gateOn, end: LiveCreditEndOpen},
		{name: "corroborated start, closing then ending: closing is charged, stops at ending",
			tl: live().phase("selling", 20).phase("closing", 200).phase("ending", 310), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(300), upper: ms(300), end: LiveCreditEndEnding, finalized: true},
		{name: "nothing after terminal: terminal alone ends the charge",
			tl: live().terminal(110, "normal_end"), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(100), upper: ms(100), end: LiveCreditEndTerminal, finalized: true},
		{name: "failure stops at failure detection",
			tl: live().terminal(70, "execution_failed"), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(60), upper: ms(60), end: LiveCreditEndFailed, finalized: true},
		{name: "ending earlier than a later terminal wins",
			tl: live().phase("ending", 60).terminal(90, "merchant_emergency_end"), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(50), upper: ms(50), end: LiveCreditEndEnding, finalized: true},
		{name: "open session accrues to now",
			tl: live(), media: media(10, "me-1"), nowSec: 70, policy: gateOn, lower: ms(60), upper: ms(60), end: LiveCreditEndOpen},
		{name: "hold is billable in full; its rows change nothing",
			tl: live().hold("cmd-hold", 20, 50).terminal(110, "normal_end"), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(100), upper: ms(100), end: LiveCreditEndTerminal, finalized: true},
		{name: "open hold at terminal still charged",
			tl: live().add(LiveCreditKindHoldStart, "hold", "cmd-hold", "start", 20, nil).terminal(110, "normal_end"), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(100), upper: ms(100), end: LiveCreditEndTerminal, finalized: true},
		{name: "runtime unusable interval is subtracted",
			tl: live().unusable("ui:u1", 30, 50, "runtime").terminal(110, "normal_end"), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(80), upper: ms(80), end: LiveCreditEndTerminal, finalized: true},
		{name: "unusable left open at terminal is closed at the end for the charge; upper ignores it",
			tl: live().unusable("ui:u1", 30, -1, "runtime").terminal(110, "normal_end"), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(20), upper: ms(100), end: LiveCreditEndTerminal, finalized: true},
		{name: "media-sourced runtime evidence and API media intervals are subtracted; overlap counted once",
			tl: live().unusable("ui:u1", 30, 50, "media").terminal(110, "normal_end"), media: media(10, "me-1", iv(40, 60), iv(95, 100)),
			nowSec: 900, policy: gateOn, lower: ms(100 - 30 - 5), upper: ms(100 - 30 - 5), end: LiveCreditEndTerminal, finalized: true},
		{name: "orphan unusable_ended without a start is ignored",
			tl: live().add(LiveCreditKindUnusableEnd, "unusable", "ui:orphan", "end", 40, nil).terminal(110, "normal_end"), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(100), upper: ms(100), end: LiveCreditEndTerminal, finalized: true},
		{name: "billing start gated off: no charge, enforcement still accrues",
			tl: live(), media: media(10, "me-1"), nowSec: 70, policy: LiveCreditPolicy{ReconciliationWait: time.Minute}, lower: 0, upper: ms(60), end: LiveCreditEndOpen},
		{name: "runtime first broadcast without API media evidence: no charge, enforcement uses the claim",
			tl: live(), nowSec: 70, policy: gateOn, lower: 0, upper: ms(60), end: LiveCreditEndOpen},
		{name: "uncorroborated runtime start is audited after the wait",
			tl: live(), nowSec: 10 + 601, policy: gateOn, lower: 0, upper: ms(601), end: LiveCreditEndOpen, audits: []string{LiveCreditAuditUncorrobo}},
		{name: "API media evidence without the runtime row: no charge",
			tl: (&lcTimeline{}).phase("warming", 0), media: media(10, "me-1"), nowSec: 70, policy: gateOn, lower: 0, upper: ms(60), end: LiveCreditEndOpen},
		{name: "API media evidence without the runtime row is audited after the wait",
			tl: (&lcTimeline{}).phase("warming", 0), media: media(10, "me-1"), nowSec: 10 + 600, policy: gateOn, lower: 0, upper: ms(600), end: LiveCreditEndOpen, audits: []string{LiveCreditAuditUncorrobo}},
		{name: "mismatched media_evidence_id: no charge and an audit row at once",
			tl: live(), media: media(10, "OTHER"), nowSec: 70, policy: gateOn, lower: 0, upper: ms(60), end: LiveCreditEndOpen, audits: []string{LiveCreditAuditMismatch}},
		{name: "lease expiry caps the charge and the enforcement bound",
			tl: live(), media: media(10, "me-1"), lease: lease(70), nowSec: 900, policy: gateOn, lower: ms(60), upper: ms(60), end: LiveCreditEndLeaseExpired, finalized: true},
		{name: "a live lease does not cap an open session",
			tl: live(), media: media(10, "me-1"), lease: lease(500), nowSec: 70, policy: gateOn, lower: ms(60), upper: ms(60), end: LiveCreditEndOpen},
		{name: "end not after start: zero and audited",
			tl: live().phase("ending", 10), media: media(10, "me-1"), nowSec: 900, policy: gateOn, lower: 0, upper: 0, end: LiveCreditEndEnding, audits: []string{LiveCreditAuditEndBefore}, finalized: true},
		{name: "gap: only the gap-free prefix is charged; enforcement ignores the gap",
			tl: func() *lcTimeline { // seq 1,2 present, 3 missing, 4 present
				l := live()
				l.seq++
				return l.phase("closing", 200)
			}(), media: media(10, "me-1"), nowSec: 250, policy: gateOn, lower: ms(0), upper: ms(240), end: LiveCreditEndOpen},
		{name: "gap with the end beyond it: charge stops at the gap point, enforcement ends at the end",
			tl: func() *lcTimeline {
				l := live()
				l.seq++
				return l.terminal(300, "normal_end")
			}(), media: media(10, "me-1"), nowSec: 400, policy: gateOn, lower: 0, upper: ms(290), end: LiveCreditEndOpen},
		{name: "gap unresolved past the reconciliation wait is audited",
			tl: func() *lcTimeline {
				l := live()
				l.seq++
				return l.terminal(300, "normal_end")
			}(), media: media(10, "me-1"), nowSec: 300 + 600, policy: gateOn, lower: 0, upper: ms(290), end: LiveCreditEndOpen, audits: []string{LiveCreditAuditMissingEvid}, finalized: true},
		{name: "gap filled: everything settles",
			tl: live().unusable("ui:u1", 40, 60, "runtime").terminal(300, "normal_end"), media: media(10, "me-1"),
			nowSec: 900, policy: gateOn, lower: ms(290 - 20), upper: ms(290 - 20), end: LiveCreditEndTerminal, finalized: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Billable(BillableInput{Evidence: tc.tl.ev, Media: tc.media, LeaseLimit: tc.lease, Now: at(tc.nowSec), Policy: tc.policy})
			if got.LowerMS != tc.lower || got.UpperMS != tc.upper {
				t.Fatalf("lower/upper = %d/%d, want %d/%d (%+v)", got.LowerMS, got.UpperMS, tc.lower, tc.upper, got)
			}
			if got.EndReason != tc.end {
				t.Fatalf("end reason = %q, want %q", got.EndReason, tc.end)
			}
			if strings.Join(got.Audits, ",") != strings.Join(tc.audits, ",") {
				t.Fatalf("audits = %v, want %v", got.Audits, tc.audits)
			}
			if got.Finalized != tc.finalized {
				t.Fatalf("finalized = %v, want %v", got.Finalized, tc.finalized)
			}
		})
	}
}

// The gap cases above build a timeline with a deliberately skipped sequence; pin that the helper
// really leaves seq 3 missing so those rows keep proving what their names say.
func TestBillableGapFixtureHasAHole(t *testing.T) {
	l := live()
	l.seq++
	l.phase("closing", 200)
	if l.ev[len(l.ev)-1].UsageSequence != 4 {
		t.Fatalf("fixture must skip sequence 3, got %d", l.ev[len(l.ev)-1].UsageSequence)
	}
}

func TestBillableGapFillSettlesTheRest(t *testing.T) {
	full := live().unusable("ui:u1", 40, 60, "runtime").terminal(300, "normal_end")
	withHole := append([]LiveCreditEvidence(nil), full.ev[:2]...)
	withHole = append(withHole, full.ev[3:]...) // drop sequence 3
	in := BillableInput{Evidence: withHole, Media: media(10, "me-1"), Now: at(400), Policy: gateOn}
	before := Billable(in)
	in.Evidence = full.ev
	after := Billable(in)
	if before.LowerMS >= after.LowerMS || after.LowerMS != ms(270) {
		t.Fatalf("filling the gap must settle the rest: before=%d after=%d", before.LowerMS, after.LowerMS)
	}
}

func TestBillableSemanticDuplicateIsOneFact(t *testing.T) {
	l := live().terminal(110, "normal_end")
	dup := l.ev[len(l.ev)-1]
	dup.UsageSequence = 99 // a second event id describing the same (interval, boundary)
	dup.OccurredAt = at(500)
	got := Billable(BillableInput{Evidence: append(l.ev, dup), Media: media(10, "me-1"), Now: at(900), Policy: gateOn})
	if got.LowerMS != ms(100) {
		t.Fatalf("duplicate fact must not move the end: %d", got.LowerMS)
	}
}

func TestBillableIsDeterministicOnTheInjectedClock(t *testing.T) {
	in := BillableInput{Evidence: live().ev, Media: media(10, "me-1"), Policy: gateOn}
	in.Now = at(100)
	a, b := Billable(in), Billable(in)
	if a.LowerMS != b.LowerMS || a.LowerMS != ms(90) {
		t.Fatalf("same clock must give the same answer: %+v %+v", a, b)
	}
	in.Now = at(160)
	if Billable(in).LowerMS != ms(150) {
		t.Fatal("a later injected clock must move the open charge")
	}
}

func TestBillableDoesNotReadTheWallClock(t *testing.T) {
	for _, f := range []string{"live_credit.go", "live_credit_evidence.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{"time.Now(", "time.Since(", "time.Until("} {
			if strings.Contains(string(src), banned) {
				t.Fatalf("%s must not call %s: the clock is injected", f, banned)
			}
		}
	}
}

func TestBillableSubMillisecondInstantsAreTruncatedNotRounded(t *testing.T) {
	e := live().ev
	e[1].OccurredAt = lcT0.Add(10*time.Second + 999*time.Microsecond)
	m := &LiveCreditMedia{MediaEvidenceID: "me-1", FirstBroadcastAt: lcT0.Add(10*time.Second + 999*time.Microsecond)}
	got := Billable(BillableInput{Evidence: e, Media: m, Now: lcT0.Add(11*time.Second + 500*time.Microsecond), Policy: gateOn})
	if got.LowerMS != 1000 {
		t.Fatalf("exact whole milliseconds, got %d", got.LowerMS)
	}
}

// Whatever the evidence, the enforcement bound never undercuts the charge, and the charge never
// goes negative: a missing report can never extend free live time.
func TestBillableUpperNeverBelowLower(t *testing.T) {
	r := rand.New(rand.NewSource(18))
	for n := 0; n < 3000; n++ {
		l := &lcTimeline{}
		sec := 0
		for i, steps := 0, r.Intn(9); i < steps; i++ {
			sec += r.Intn(40)
			switch r.Intn(7) {
			case 0:
				l.broadcast(sec, "me-1")
			case 1:
				l.phase([]string{"warming", "selling", "closing", "ending"}[r.Intn(4)], sec)
			case 2:
				l.unusable("ui:u"+string(rune('a'+i)), sec, sec+r.Intn(30), "runtime")
			case 3:
				l.unusable("ui:o"+string(rune('a'+i)), sec, -1, "media")
			case 4:
				l.terminal(sec, []string{"normal_end", "execution_failed"}[r.Intn(2)])
			case 5:
				l.hold("h"+string(rune('a'+i)), sec, sec+r.Intn(20))
			default:
				l.seq += int64(r.Intn(3)) // holes
			}
		}
		var m *LiveCreditMedia
		if r.Intn(3) > 0 {
			m = media(r.Intn(60), []string{"me-1", "x"}[r.Intn(2)], iv(r.Intn(60), r.Intn(120)))
		}
		var lease *time.Time
		if r.Intn(3) == 0 {
			v := at(r.Intn(300))
			lease = &v
		}
		in := BillableInput{Evidence: l.ev, Media: m, LeaseLimit: lease, Now: at(sec + r.Intn(500)), Policy: gateOn}
		got := Billable(in)
		if got.LowerMS < 0 || got.UpperMS < got.LowerMS {
			t.Fatalf("invariant broken: %+v for %+v", got, in)
		}
	}
}
