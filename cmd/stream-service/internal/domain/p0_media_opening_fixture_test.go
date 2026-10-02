package domain

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// F1: same bytes as the Runtime fixture and ai-connector testdata (C-MEDIA-001).
func TestMediaOpeningSharedFixtureDecodes(t *testing.T) {
	raw, err := os.ReadFile("testdata/opening_media_playback_started.json")
	if err != nil {
		t.Fatal(err)
	}
	var o MediaOpening
	if err := json.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	if o.PlaybackStartedAt == nil || !o.PlaybackStartedAt.Equal(time.Date(2025, 9, 30, 10, 0, 0, 250000000, time.UTC)) {
		t.Fatalf("playback_started_at = %v", o.PlaybackStartedAt)
	}
}
