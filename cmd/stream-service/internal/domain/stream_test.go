package domain

import "testing"

func TestCanTransition(t *testing.T) {
	tests := []struct {
		name string
		from StreamStatus
		to   StreamStatus
		want bool
	}{
		{name: "scheduled to preparing", from: StatusScheduled, to: StatusPreparing, want: true},
		{name: "draft to failed for emergency stop", from: StatusDraft, to: StatusFailed, want: true},
		{name: "scheduled to failed for emergency stop", from: StatusScheduled, to: StatusFailed, want: true},
		{name: "preparing to live", from: StatusPreparing, to: StatusLive, want: true},
		{name: "live to paused", from: StatusLive, to: StatusPaused, want: true},
		{name: "paused to live", from: StatusPaused, to: StatusLive, want: true},
		{name: "ended is terminal", from: StatusEnded, to: StatusLive, want: false},
		{name: "cannot skip draft to live", from: StatusDraft, to: StatusLive, want: false},
		{name: "ending to canceled (P0 pre-live cancel)", from: StatusEnding, to: StatusCanceled, want: true},
		{name: "same status is not transition", from: StatusLive, to: StatusLive, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CanTransition(tt.from, tt.to); got != tt.want {
				t.Fatalf("CanTransition(%s, %s) = %v, want %v", tt.from, tt.to, got, tt.want)
			}
		})
	}
}
