package domain

import (
	"fmt"
	"time"
)

type CostQuery struct {
	Period    TimeRange
	SessionID string
	GroupBy   string
	Interval  string
}

type CostAggregate struct {
	TotalMicros int64
	EventCount  uint64
}

type CostBucket struct {
	Timestamp  time.Time
	CostMicros int64
	EventCount uint64
}

type CostGroup struct {
	Key        string
	CostMicros int64
	EventCount uint64
}

type CostSummary struct {
	TotalCostUSD           string `json:"total_cost_usd"`
	AverageCostPerEventUSD string `json:"average_cost_per_event_usd"`
	EventCount             uint64 `json:"event_count"`
	Currency               string `json:"currency"`
	PricingBasis           string `json:"pricing_basis"`
}

type CostPoint struct {
	Timestamp         time.Time `json:"timestamp"`
	CostUSD           string    `json:"cost_usd"`
	CumulativeCostUSD string    `json:"cumulative_cost_usd"`
	EventCount        uint64    `json:"event_count"`
}

type CostBreakdownItem struct {
	Key        string  `json:"key"`
	CostUSD    string  `json:"cost_usd"`
	EventCount uint64  `json:"event_count"`
	Percentage float64 `json:"percentage"`
}

type CostReport struct {
	From      time.Time           `json:"from"`
	To        time.Time           `json:"to"`
	Interval  string              `json:"interval"`
	SessionID string              `json:"session_id,omitempty"`
	GroupBy   string              `json:"group_by"`
	Summary   CostSummary         `json:"summary"`
	Points    []CostPoint         `json:"points"`
	Breakdown []CostBreakdownItem `json:"breakdown"`
}

func FormatMicrosUSD(value int64) string {
	if value < 0 {
		return "0.000000"
	}
	return fmt.Sprintf("%d.%06d", value/1_000_000, value%1_000_000)
}
