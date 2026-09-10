package domain

import "context"

type MetricsRepository interface {
	ViewerMetrics(context.Context, string, ViewerQuery) (ViewerSummary, []ViewerPoint, error)
	LatencyMetrics(context.Context, string, LatencyQuery) (LatencySummary, []LatencyPoint, error)
	CostMetrics(context.Context, string, CostQuery) (CostAggregate, []CostBucket, []CostGroup, error)
}
