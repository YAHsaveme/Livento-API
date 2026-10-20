package config

import (
	"slices"
	"testing"
)

// M7.3: ai.cost.reported never reaches ClickHouse analytics: it is not a default consumer topic.
func TestCostReportedIsNotAnAnalyticsTopic(t *testing.T) {
	if slices.Contains(DefaultTopics(), "ai.cost.reported") {
		t.Fatal("ai.cost.reported must not be consumed by analytics")
	}
}
