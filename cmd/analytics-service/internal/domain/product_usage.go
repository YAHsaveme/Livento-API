package domain

import (
	"context"
	"errors"
	"time"
)

var ErrProductConsentRequired = errors.New("studio consent required")
var ErrInvalidProductUsage = errors.New("invalid studio product usage")

const ProductUsagePolicyVersion = "1"

type ProductConsent struct {
	Status        string     `json:"status"`
	PolicyVersion string     `json:"policy_version"`
	UpdatedAt     *time.Time `json:"updated_at"`
}

// WithGranted holds the consent lock until write completes. Revocation therefore
// waits for in-flight writes and forbids every write after it returns.
type ProductConsentRepository interface {
	Consent(context.Context, string) (ProductConsent, error)
	SetConsent(context.Context, string, string, string) (ProductConsent, error)
	WithGranted(context.Context, string, func(time.Time) error) error
}

type ProductUsageInput struct {
	EventID     string    `json:"event_id"`
	EventType   string    `json:"event_type"`
	SessionID   string    `json:"session_id"`
	RouteKey    string    `json:"route_key"`
	FeatureKey  string    `json:"feature_key,omitempty"`
	DeviceClass string    `json:"device_class"`
	OccurredAt  time.Time `json:"occurred_at"`
}
type ProductUsageBatch struct {
	Events []ProductUsageInput `json:"events"`
}
type ProductUsageEvent struct {
	EventID, EventType, TenantID, UserHash, SessionHash, RouteKey, FeatureKey, DeviceClass string
	OccurredAt, ReceivedAt                                                                 time.Time
	ExpiresAt                                                                              time.Time
}
type ProductUsageRepository interface {
	WriteProductUsage(context.Context, []ProductUsageEvent) error
	ProductUsageReport(context.Context, TimeRange, time.Time) (ProductUsageStats, error)
}
type ProductUsageBreakdown struct {
	Key    string `json:"key"`
	Events uint64 `json:"events"`
}
type ProductUsagePoint struct {
	Timestamp time.Time `json:"timestamp"`
	Users     uint64    `json:"users"`
	Sessions  uint64    `json:"sessions"`
	Events    uint64    `json:"events"`
}
type ProductUsageStats struct {
	TotalSessions2m, TotalSessions30m                        uint64
	Events, Users, Sessions, ActiveWorkspaces, DAU, WAU, MAU uint64
	ActiveNow, Active30m, Sessions2m, Sessions30m            uint64
	Projects, LivePrepare                                    uint64
	EngagedSeconds                                           float64
	CoveredSessions                                          uint64
	Routes, Features                                         []ProductUsageBreakdown
	Points                                                   []ProductUsagePoint
}

type ProductConsentCoverage struct {
	Availability string    `json:"availability"`
	GrantedUsers *uint64   `json:"granted_users"`
	TotalUsers   *uint64   `json:"total_users"`
	Reason       string    `json:"reason,omitempty"`
	Scope        string    `json:"scope"`
	AsOf         time.Time `json:"as_of"`
}
