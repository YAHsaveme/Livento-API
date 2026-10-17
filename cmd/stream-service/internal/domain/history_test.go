package domain

import (
	"errors"
	"testing"
	"time"
)

func TestClassifyEndReasonCoversEveryTerminalValueAndDefaultsToUnknown(t *testing.T) {
	cases := []struct {
		status          StreamStatus
		reason, failure string
		want            EndReason
	}{
		{StatusEnded, "normal_end", "", EndReasonNormal},
		{StatusEnded, "merchant_emergency_end", "", EndReasonMerchantStop},
		{StatusEnded, "entitlement_exhausted", "", EndReasonCreditExhausted},
		{StatusCanceled, "pre_live_cancel", "", EndReasonCanceledBefore},
		{StatusFailed, "execution_failed", "runtime_lost", EndReasonSystemError},
		{StatusFailed, "execution_failed", "runtime_error", EndReasonSystemError},
		{StatusFailed, "execution_failed", "platform_failed", EndReasonPlatformError},
		{StatusFailed, "execution_failed", "media_failed", EndReasonMediaError},
		{StatusFailed, "execution_failed", "control_lost", EndReasonControlLost},
		{StatusFailed, "execution_failed", "safety_failed", EndReasonSafety},
		{StatusFailed, "execution_failed", "cleanup_failed", EndReasonCleanup},
		{StatusFailed, "execution_failed", "something_new", EndReasonUnknown},
		{StatusEnded, "a_reason_added_later", "", EndReasonUnknown},
		{StatusEnded, "", "", EndReasonUnknown},  // finished but no terminal record
		{StatusFailed, "", "", EndReasonUnknown}, // same
		{StatusLive, "", "", EndReasonNotEnded},  // still running
		{StatusScheduled, "", "", EndReasonNotEnded},
	}
	for _, c := range cases {
		got := ClassifyEndReason(c.status, c.reason, c.failure)
		if got != c.want {
			t.Fatalf("%s/%s/%s = %s, want %s", c.status, c.reason, c.failure, got, c.want)
		}
		if got.Label() == "" {
			t.Fatalf("%s has no Vietnamese label", got)
		}
	}
	// every failure carries a next step the merchant can act on; success paths carry none
	for _, r := range []EndReason{EndReasonSystemError, EndReasonPlatformError, EndReasonMediaError, EndReasonControlLost, EndReasonSafety, EndReasonCleanup, EndReasonCreditExhausted, EndReasonUnknown} {
		if r.NextStep() == "" {
			t.Fatalf("%s needs a next step", r)
		}
	}
	if EndReasonNormal.NextStep() != "" {
		t.Fatal("a normal end needs no next step")
	}
}

func TestHistoryCursorRoundTripAndRejection(t *testing.T) {
	at := time.Date(2026, 10, 16, 3, 4, 5, 123456000, time.UTC)
	c := HistoryCursor{SortAt: at, ID: "632ca13f-0000-4000-8000-000000000001"}
	got, err := DecodeHistoryCursor(c.Encode())
	if err != nil || !got.SortAt.Equal(at) || got.ID != c.ID {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if got, err := DecodeHistoryCursor(""); got != nil || err != nil {
		t.Fatalf("empty cursor = first page: %+v %v", got, err)
	}
	for _, bad := range []string{"%%%", "bm9wZQ", HistoryCursor{SortAt: at, ID: "short"}.Encode(), HistoryCursor{SortAt: at, ID: "zzzzzzzz-zzzz-zzzz-zzzz-zzzzzzzzzzzz"}.Encode()} {
		if _, err := DecodeHistoryCursor(bad); !errors.Is(err, ErrInvalidHistoryQuery) {
			t.Fatalf("%q must be refused: %v", bad, err)
		}
	}
}

func TestNormalizeHistoryFilterBoundsWindowAndPage(t *testing.T) {
	now := time.Date(2026, 10, 17, 0, 0, 0, 0, time.UTC)
	f, err := NormalizeHistoryFilter(HistoryFilter{}, now)
	if err != nil || !f.To.Equal(now) || f.To.Sub(f.From) != HistoryDefaultWindow || f.Limit != HistoryDefaultLimit {
		t.Fatalf("defaults: %+v %v", f, err)
	}
	if f, _ := NormalizeHistoryFilter(HistoryFilter{Limit: 100000}, now); f.Limit != HistoryMaxLimit {
		t.Fatalf("limit is capped: %d", f.Limit)
	}
	if _, err := NormalizeHistoryFilter(HistoryFilter{From: now.Add(-400 * 24 * time.Hour), To: now}, now); !errors.Is(err, ErrInvalidHistoryQuery) {
		t.Fatalf("a window over 366 days is refused: %v", err)
	}
	if _, err := NormalizeHistoryFilter(HistoryFilter{From: now, To: now.Add(-time.Hour)}, now); !errors.Is(err, ErrInvalidHistoryQuery) {
		t.Fatalf("an inverted window is refused: %v", err)
	}
	if _, err := NormalizeHistoryFilter(HistoryFilter{Status: "bogus"}, now); !errors.Is(err, ErrInvalidHistoryQuery) {
		t.Fatalf("an unknown status is refused: %v", err)
	}
}
