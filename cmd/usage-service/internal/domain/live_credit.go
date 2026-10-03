package domain

import (
	"sort"
	"time"
)

// P0-FB-018 D1: billable AI-live time as a pure function of accepted evidence.
//
// Nothing here reads a clock, a database or the environment: the caller injects `Now`.
// Amounts are exact milliseconds (H1). Instants are truncated to whole milliseconds on input and
// never rounded afterwards; no credit conversion exists.

const (
	LiveCreditKindFirstBroadcast = "first_ai_broadcast"
	LiveCreditKindPhaseChanged   = "phase_changed"
	LiveCreditKindUnusableStart  = "unusable_started"
	LiveCreditKindUnusableEnd    = "unusable_ended"
	LiveCreditKindHoldStart      = "hold_started"
	LiveCreditKindHoldEnd        = "hold_ended"
	LiveCreditKindTerminal       = "terminal"

	LiveCreditPhaseEnding = "phase:ending"

	LiveCreditEndOpen          = "open"
	LiveCreditEndEnding        = "ending"
	LiveCreditEndTerminal      = "terminal_ended"
	LiveCreditEndFailed        = "terminal_failed"
	LiveCreditEndLeaseExpired  = "lease_expired"
	liveCreditReasonFailed     = "execution_failed"
	LiveCreditAuditMismatch    = "media_evidence_mismatch"
	LiveCreditAuditUncorrobo   = "missing_corroboration"
	LiveCreditAuditEndBefore   = "end_not_after_start"
	LiveCreditAuditMissingEvid = "unbilled_missing_evidence"
)

// LiveCreditIdentity is executioncontract.Identity.
type LiveCreditIdentity struct {
	TenantID          string
	BusinessSessionID string
	RuntimeSessionID  string
	Generation        string
}

// LiveCreditEvidence is one accepted, validated, semantically deduplicated evidence fact.
type LiveCreditEvidence struct {
	Kind            string
	IntervalKind    string
	IntervalID      string
	Boundary        string
	UsageSequence   int64
	OccurredAt      time.Time
	HealthSource    string
	ReasonCode      string
	MediaEvidenceID string // first_ai_broadcast only
}

type LiveCreditInterval struct {
	Start time.Time
	End   *time.Time // nil = open
}

// LiveCreditMedia is the API-side media evidence (port; see usecase.LiveCreditMediaSource).
type LiveCreditMedia struct {
	MediaEvidenceID  string
	FirstBroadcastAt time.Time
	Unusable         []LiveCreditInterval // media/platform unusable intervals
	// Last positive observation per source (010 media_last_ok_at / platform_last_ok_at). Nil means
	// never observed. Used only for the UNKNOWN-time subtraction of the charge.
	MediaLastOKAt    *time.Time
	PlatformLastOKAt *time.Time
}

type LiveCreditPolicy struct {
	// BillingStartEnabled gates the charge: false means no session is ever charged because the
	// start cannot be established (010 media evidence not yet wired). Enforcement still accrues.
	BillingStartEnabled bool
	// ReconciliationWait bounds how long an unresolved usage_sequence gap may hold settlement back.
	ReconciliationWait time.Duration
	// HealthStaleness is the horizon of an ok observation: media/platform time not covered by one
	// within it is UNKNOWN and is not charged (missing health evidence is never proof of billable
	// health). 0 disables the UNKNOWN subtraction. The enforcement upper bound never subtracts it.
	HealthStaleness time.Duration
}

type BillableInput struct {
	Evidence []LiveCreditEvidence
	Media    *LiveCreditMedia
	// LeaseLimit is the latest granted_until of the identity's leases, nil when none was issued.
	// Nothing is billed or accrued after it: the Runtime stops at lease expiry.
	LeaseLimit *time.Time
	Now        time.Time
	Policy     LiveCreditPolicy
}

type BillableResult struct {
	// LowerMS is the charge: gap-free prefix, corroborated start, unusable time subtracted.
	LowerMS int64
	// UpperMS is the enforcement bound: all evidence, gaps ignored, never below LowerMS.
	UpperMS int64
	// SettledThrough is the instant the charge was computed through (zero when nothing accrued).
	SettledThrough time.Time
	EndReason      string
	// Audits are deterministic reasons; each becomes at most one zero-amount adjustment per identity.
	Audits []string
	// Finalized is true when more time cannot accrue without new evidence.
	Finalized bool
}

type liveCreditView struct {
	fb        *LiveCreditEvidence
	end       *time.Time
	endReason string
	unusable  []LiveCreditInterval
}

func Billable(in BillableInput) BillableResult {
	ev := normalizeLiveCreditEvidence(in.Evidence)
	k, gapOpen := gapFreePrefix(ev)
	prefix := ev[:k]
	var gapPoint time.Time
	if k > 0 {
		gapPoint = prefix[k-1].OccurredAt
	}

	var res BillableResult
	all := summarizeLiveCredit(ev)
	pre := summarizeLiveCredit(prefix)

	// Upper bound (enforcement): the media start when the API has one, else the Runtime's claim.
	upperStart := time.Time{}
	switch {
	case in.Media != nil:
		upperStart = in.Media.FirstBroadcastAt
	case all.fb != nil:
		upperStart = all.fb.OccurredAt
	}
	if !upperStart.IsZero() {
		end, _ := boundedEnd(all, in.LeaseLimit, in.Now)
		res.UpperMS = accrued(upperStart, end, closedOnly(all.unusable, in.Media, true))
	}

	// Lower bound (charge).
	end, reason := boundedEnd(pre, in.LeaseLimit, in.Now)
	res.EndReason = reason
	unknownPending := false
	start, startOK, audits := chargeStart(pre, in.Media, in.Policy, in.Now)
	res.Audits = audits
	if startOK {
		capped := gapOpen && gapPoint.Before(end)
		if capped {
			end = gapPoint
		}
		switch {
		case !end.After(start):
			if reason != LiveCreditEndOpen && !capped {
				res.Audits = append(res.Audits, LiveCreditAuditEndBefore)
			}
		default:
			ivs := openClosedAt(pre.unusable, in.Media, true, end)
			unknown := unknownWindows(in.Media, end, in.Policy.HealthStaleness)
			res.LowerMS = accrued(start, end, append(ivs, unknown...))
			res.SettledThrough = end
			// A late observation can still prove subtracted UNKNOWN time healthy: stay open for the
			// reconciliation wait after the end.
			unknownPending = accrued(start, end, ivs) != res.LowerMS && in.Now.Before(end.Add(in.Policy.ReconciliationWait))
		}
	}
	if gapOpen {
		first := ev[k].OccurredAt
		if !in.Now.Before(first.Add(in.Policy.ReconciliationWait)) {
			res.Audits = append(res.Audits, LiveCreditAuditMissingEvid)
		}
	}
	if res.UpperMS < res.LowerMS {
		res.UpperMS = res.LowerMS
	}
	res.Finalized = reason != LiveCreditEndOpen && !gapOpen && !unknownPending
	return res
}

// chargeStart returns the corroborated billing start. A start needs the API media evidence AND a
// Runtime first_ai_broadcast row with the same media_evidence_id (H5): either side alone, or two
// different ids, charges nothing. Absence is audited only after the reconciliation wait.
func chargeStart(v liveCreditView, media *LiveCreditMedia, p LiveCreditPolicy, now time.Time) (time.Time, bool, []string) {
	if !p.BillingStartEnabled {
		return time.Time{}, false, nil
	}
	switch {
	case v.fb != nil && media != nil && v.fb.MediaEvidenceID == media.MediaEvidenceID:
		return media.FirstBroadcastAt, true, nil
	case v.fb != nil && media != nil:
		return time.Time{}, false, []string{LiveCreditAuditMismatch}
	case v.fb != nil || media != nil:
		var seen time.Time
		if v.fb != nil {
			seen = v.fb.OccurredAt
		} else {
			seen = media.FirstBroadcastAt
		}
		if !now.Before(seen.Add(p.ReconciliationWait)) {
			return time.Time{}, false, []string{LiveCreditAuditUncorrobo}
		}
	}
	return time.Time{}, false, nil
}

// boundedEnd is the earliest of the evidenced end (phase:ending start or terminal), the lease
// limit, and now (an open session accrues to now).
func boundedEnd(v liveCreditView, lease *time.Time, now time.Time) (time.Time, string) {
	end, reason := now, LiveCreditEndOpen
	if v.end != nil && !v.end.After(end) {
		end, reason = *v.end, v.endReason
	}
	if lease != nil && lease.Before(end) {
		end, reason = *lease, LiveCreditEndLeaseExpired
	}
	return end, reason
}

func summarizeLiveCredit(ev []LiveCreditEvidence) liveCreditView {
	var v liveCreditView
	open := map[string]int{} // interval_id -> index in v.unusable
	for i := range ev {
		e := ev[i]
		switch e.Kind {
		case LiveCreditKindFirstBroadcast:
			if v.fb == nil {
				v.fb = &ev[i]
			}
		case LiveCreditKindPhaseChanged:
			if e.IntervalKind == LiveCreditPhaseEnding {
				v.setEnd(e.OccurredAt, LiveCreditEndEnding)
			}
		case LiveCreditKindTerminal:
			reason := LiveCreditEndTerminal
			if e.ReasonCode == liveCreditReasonFailed {
				reason = LiveCreditEndFailed
			}
			v.setEnd(e.OccurredAt, reason)
		case LiveCreditKindUnusableStart:
			open[e.IntervalID] = len(v.unusable)
			v.unusable = append(v.unusable, LiveCreditInterval{Start: e.OccurredAt})
		case LiveCreditKindUnusableEnd:
			// closes the interval with the same id when its start is present; an orphan end is ignored.
			if j, ok := open[e.IntervalID]; ok {
				t := e.OccurredAt
				v.unusable[j].End = &t
				delete(open, e.IntervalID)
			}
		}
		// hold_started / hold_ended deliberately change nothing: Hold is billable (H7).
	}
	return v
}

func (v *liveCreditView) setEnd(t time.Time, reason string) {
	if v.end == nil || t.Before(*v.end) {
		v.end, v.endReason = &t, reason
	}
}

// normalizeLiveCreditEvidence sorts by usage_sequence and drops a repeated (interval_id, boundary).
func normalizeLiveCreditEvidence(in []LiveCreditEvidence) []LiveCreditEvidence {
	ev := append([]LiveCreditEvidence(nil), in...)
	sort.SliceStable(ev, func(i, j int) bool { return ev[i].UsageSequence < ev[j].UsageSequence })
	seen := map[[2]string]bool{}
	out := ev[:0]
	for _, e := range ev {
		key := [2]string{e.IntervalID, e.Boundary}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	return out
}

// gapFreePrefix returns how many leading items form the sequence 1..k and whether a later item
// proves that evidence is missing (an item exists after the gap).
func gapFreePrefix(ev []LiveCreditEvidence) (int, bool) {
	k := 0
	for k < len(ev) && ev[k].UsageSequence == int64(k+1) {
		k++
	}
	return k, k < len(ev)
}

// closedOnly returns the intervals whose end is known (upper bound: an open interval might have
// ended in a gap, so it is never subtracted) plus the closed media/platform intervals.
func closedOnly(runtime []LiveCreditInterval, media *LiveCreditMedia, withMedia bool) []LiveCreditInterval {
	var out []LiveCreditInterval
	for _, iv := range runtime {
		if iv.End != nil {
			out = append(out, iv)
		}
	}
	if withMedia && media != nil {
		for _, iv := range media.Unusable {
			if iv.End != nil {
				out = append(out, iv)
			}
		}
	}
	return out
}

// openClosedAt returns the intervals with every open interval closed at `end` (lower bound: an
// interval left open at the end is unusable until the end).
func openClosedAt(runtime []LiveCreditInterval, media *LiveCreditMedia, withMedia bool, end time.Time) []LiveCreditInterval {
	closeAll := func(src []LiveCreditInterval) (out []LiveCreditInterval) {
		for _, iv := range src {
			if iv.End == nil {
				t := end
				iv.End = &t
			}
			out = append(out, iv)
		}
		return out
	}
	out := closeAll(runtime)
	if withMedia && media != nil {
		out = append(out, closeAll(media.Unusable)...)
	}
	return out
}

// accrued is [start,end) minus the union of the intervals, in whole milliseconds.
func accrued(start, end time.Time, ivs []LiveCreditInterval) int64 {
	s, e := start.UnixMilli(), end.UnixMilli()
	if e <= s {
		return 0
	}
	type span struct{ a, b int64 }
	spans := make([]span, 0, len(ivs))
	for _, iv := range ivs {
		a, b := iv.Start.UnixMilli(), e
		if iv.End != nil {
			b = iv.End.UnixMilli()
		}
		if a < s {
			a = s
		}
		if b > e {
			b = e
		}
		if b > a {
			spans = append(spans, span{a, b})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].a < spans[j].a })
	total := e - s
	var curA, curB int64
	have := false
	for _, sp := range spans {
		if !have || sp.a > curB {
			if have {
				total -= curB - curA
			}
			curA, curB, have = sp.a, sp.b, true
			continue
		}
		if sp.b > curB {
			curB = sp.b
		}
	}
	if have {
		total -= curB - curA
	}
	return total
}

// unknownWindows returns the time that no ok observation covers within the staleness horizon, per
// source (media and platform), as closed intervals ending at `end`. A source never observed is
// unknown throughout. Observations only move forward (010 keeps the latest), so an observation
// older than the horizon leaves the tail after last_ok+horizon unknown. Earlier gaps between
// observations cannot be seen from a single latest timestamp and are treated as covered.
func unknownWindows(m *LiveCreditMedia, end time.Time, horizon time.Duration) []LiveCreditInterval {
	if m == nil || horizon <= 0 {
		return nil
	}
	var out []LiveCreditInterval
	for _, last := range []*time.Time{m.MediaLastOKAt, m.PlatformLastOKAt} {
		from := time.Time{} // never observed: unknown from the beginning (clipped to the start)
		if last != nil {
			from = last.Add(horizon)
		}
		if from.Before(end) {
			e := end
			out = append(out, LiveCreditInterval{Start: from, End: &e})
		}
	}
	return out
}
