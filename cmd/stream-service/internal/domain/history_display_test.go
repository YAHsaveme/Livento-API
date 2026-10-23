package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHistoryJSONExposesDisplayClockAndKind(t *testing.T) {
	at := time.Date(2026, 10, 22, 17, 0, 0, 0, time.UTC)
	b, err := json.Marshal(HistoryItem{SortAt: at, TimeKind: "failed", ScheduledStartAt: at.Add(30 * time.Minute)})
	if err != nil || !strings.Contains(string(b), `"display_at":"2026-10-22T17:00:00Z"`) || !strings.Contains(string(b), `"time_kind":"failed"`) {
		t.Fatalf("clock contract %s %v", b, err)
	}
	c, err := DecodeHistoryCursor((HistoryCursor{SortAt: at, ID: "11111111-1111-4111-8111-111111111111"}).Encode())
	if err != nil || !c.SortAt.Equal(at) {
		t.Fatalf("cursor must use same instant %+v %v", c, err)
	}
}
