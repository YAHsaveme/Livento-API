package domain

import (
	"slices"
	"testing"
)

// M7.3: ai.cost.reported never reaches viewers: the realtime gateway does not subscribe to it.
func TestCostReportedIsNotARealtimeTopic(t *testing.T) {
	if slices.Contains(DefaultTopics(), "ai.cost.reported") {
		t.Fatal("ai.cost.reported must not be fanned out by the realtime gateway")
	}
}
