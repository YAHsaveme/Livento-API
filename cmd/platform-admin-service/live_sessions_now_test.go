package main

import (
	"encoding/json"
	"testing"
)

func TestOverviewLiveSessionsNowIsCountOnly(t *testing.T) {
	v := 3.0
	b, err := json.Marshal(AdminOverviewResult{LiveSessionsNow: adminMeasuredValue{Availability: "available", Reason: "r", Value: &v}})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	got, _ := m["live_sessions_now"].(map[string]any)
	if got["value"] != 3.0 || got["availability"] != "available" || len(got) != 3 {
		t.Fatalf("unexpected shape: %v", got)
	}
}
