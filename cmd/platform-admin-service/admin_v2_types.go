package main

import "time"

type businessQuery struct {
	From, To                                      time.Time
	ObservedAt                                    time.Time
	Bucket                                        string
	Limit, Offset                                 int
	Search, State, Plan                           string
	AccountKind, OrganizationKind, OperatingScale string
	CustomerID                                    string // internal exact-target detail read; never parsed from filters
	OrderStatus, CreditGrant                      string // revenue-orders only: closed enums validated in the handler
	TimeBasis, OrderID                            string // revenue-orders only
	PlanCode, ProductKind                         string // revenue, revenue-orders, revenue-plans: exact plan code and closed product kind
}

// unavailableField deliberately carries no inferred value.
type unavailableField struct {
	Availability string `json:"availability"`
	Reason       string `json:"reason"`
}
type adminTimestampValue struct {
	Availability string     `json:"availability"`
	Reason       string     `json:"reason,omitempty"`
	Value        *time.Time `json:"value"`
}
type adminMeasuredValue struct {
	Availability string   `json:"availability"`
	Reason       string   `json:"reason"`
	Value        *float64 `json:"value"`
}

type adminRateValue struct {
	adminMeasuredValue
	Numerator   *int64 `json:"numerator"`
	Denominator *int64 `json:"denominator"`
}

type AdminRevenueComparison struct {
	Window       window             `json:"window"`
	PaidRevenue  adminMeasuredValue `json:"paid_revenue_vnd"`
	DeltaVND     adminMeasuredValue `json:"delta_vnd"`
	DeltaPercent adminMeasuredValue `json:"delta_percent"`
}

func measured(v float64) adminMeasuredValue {
	return adminMeasuredValue{Availability: "available", Reason: "recorded_source_value", Value: &v}
}
func unknownValue(reason string) adminMeasuredValue {
	return adminMeasuredValue{Availability: "unknown", Reason: reason}
}

type CustomerSubscription struct {
	TenantID           string     `json:"tenant_id"`
	PlanID             string     `json:"plan_id"`
	PlanCode           string     `json:"plan_code"`
	PlanName           string     `json:"plan_name"`
	Status             string     `json:"status"`
	CurrentPeriodStart *time.Time `json:"current_period_start"`
	CurrentPeriodEnd   *time.Time `json:"current_period_end"`
}
type CustomerWorkspace struct {
	ID              string                 `json:"id"`
	Name            string                 `json:"name"`
	Role            string                 `json:"role"`
	JoinedAt        time.Time              `json:"joined_at"`
	Subscriptions   []CustomerSubscription `json:"subscriptions"`
	BusinessProfile businessProfile        `json:"business_profile"`
}

// AdminCustomer has no raw contact field: email/phone exist only as masked
// forms (null = channel absent). Raw values require the audited reveal route.
type AdminCustomer struct {
	ID                   string              `json:"id"`
	Name                 *string             `json:"name"`
	EmailMasked          *string             `json:"email_masked"`
	Active               bool                `json:"active"`
	SignupAt             time.Time           `json:"signup_at"`
	PhoneMasked          *string             `json:"phone_masked"`
	PhoneVerifiedAt      *time.Time          `json:"phone_verified_at"`
	EmailConsent         string              `json:"email_consent"`
	PhoneConsent         string              `json:"phone_consent"`
	ConsentUpdatedAt     *time.Time          `json:"consent_updated_at"`
	LastPaidAt           *time.Time          `json:"last_paid_at"`
	Workspaces           []CustomerWorkspace `json:"workspaces"`
	WorkspacesHasMore    bool                `json:"workspaces_has_more"`
	SubscriptionsHasMore bool                `json:"subscriptions_has_more"`
	LastActivity         adminTimestampValue `json:"last_activity"`
	AuthProvider         unavailableField    `json:"auth_provider"`
}
type AdminUsersResult struct {
	Items  []AdminCustomer `json:"items"`
	Total  int64           `json:"total"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
}
type AdminSignupBucket struct {
	At    time.Time `json:"at"`
	Users int64     `json:"users"`
}
type AdminOverviewResult struct {
	Window                 window                   `json:"window"`
	RegisteredUsers        int64                    `json:"registered_users"`
	NewUsers               int64                    `json:"new_users"`
	TotalWorkspaces        int64                    `json:"total_workspaces"`
	NewWorkspaces          int64                    `json:"new_workspaces"`
	ActiveUsers            int64                    `json:"active_users"`
	InactiveUsers          int64                    `json:"inactive_users"`
	CustomersWithWorkspace int64                    `json:"customers_with_workspace"`
	CustomersWithPhone     int64                    `json:"customers_with_phone"`
	SurveyEmailEligible    int64                    `json:"survey_email_eligible"`
	SurveyPhoneEligible    int64                    `json:"survey_phone_eligible"`
	SignupSeries           []AdminSignupBucket      `json:"signup_series"`
	Bucket                 string                   `json:"bucket"`
	TimeZone               string                   `json:"time_zone"`
	ObservedAt             time.Time                `json:"observed_at"`
	AccountStateSemantics  string                   `json:"account_state_semantics"`
	SignupPaymentFunnel    AdminSignupPaymentFunnel `json:"signup_payment_funnel"`
	// LiveSessionsNow is a bare count of business-status live sessions; never rows or tenant ids.
	LiveSessionsNow adminMeasuredValue `json:"live_sessions_now"`
}
type AdminRevenueBucket struct {
	At         time.Time `json:"at"`
	PaidCount  int64     `json:"paid_count"`
	RevenueVND float64   `json:"revenue_vnd"`
}
type AdminRevenueGroup struct {
	ID string `json:"id"`
	// Label is the readable name of the group when the id is opaque (the plan code for a plan group).
	Label      *string `json:"label"`
	PaidCount  int64   `json:"paid_count"`
	RevenueVND float64 `json:"revenue_vnd"`
}
type AdminRevenueResult struct {
	Window             window                 `json:"window"`
	Transactions       int64                  `json:"transactions"`
	Pending            int64                  `json:"pending"`
	Failed             int64                  `json:"failed"`
	Cancelled          int64                  `json:"cancelled"`
	Expired            int64                  `json:"expired"`
	PaidCount          int64                  `json:"paid_count"`
	PaidRevenue        adminMeasuredValue     `json:"paid_revenue_vnd"`
	AOV                adminMeasuredValue     `json:"aov_vnd"`
	MRR                adminMeasuredValue     `json:"mrr"`
	ARR                adminMeasuredValue     `json:"arr"`
	Refunds            adminMeasuredValue     `json:"refunds"`
	Series             []AdminRevenueBucket   `json:"series"`
	ByPlan             []AdminRevenueGroup    `json:"by_plan"`
	ByMerchant         []AdminRevenueGroup    `json:"by_merchant"`
	ByProvider         []AdminRevenueGroup    `json:"by_provider"`
	ByKind             []AdminRevenueGroup    `json:"by_kind"`
	PaymentOperations  AdminPaymentOperations `json:"payment_operations"`
	Limit              int                    `json:"limit"`
	Offset             int                    `json:"offset"`
	Bucket             string                 `json:"bucket"`
	TimeZone           string                 `json:"time_zone"`
	ObservedAt         time.Time              `json:"observed_at"`
	StatusSemantics    string                 `json:"transaction_status_semantics"`
	PaymentSuccessRate adminRateValue         `json:"payment_success_rate"`
	FirstTimePayers    adminMeasuredValue     `json:"first_time_payers"`
	PreviousPeriod     AdminRevenueComparison `json:"previous_period"`
}

// Current states of orders created in the selected [from,to) window and plan.
// Missing source columns fail the read; they are never reported as zero.
type AdminPaymentOperations struct {
	UnsettledOrders    int64 `json:"unsettled_orders"`
	CreditGrantPending int64 `json:"credit_grant_pending"`
	CreditGrantFailed  int64 `json:"credit_grant_failed"`
	PaidAfterExpiry    int64 `json:"paid_after_expiry"`
	ReconciledOrders   int64 `json:"reconciled_orders"`
}
type AdminMerchant struct {
	ID        string    `json:"id"`
	Name      *string   `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	Customers int64     `json:"customers"`
}
type AdminMerchantsResult struct {
	Items  []AdminMerchant `json:"items"`
	Total  int64           `json:"total"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
}
type AdminAuditAggregate struct {
	Route          string    `json:"route"`
	Outcome        string    `json:"outcome"`
	Events         int64     `json:"events"`
	LastRecordedAt time.Time `json:"last_recorded_at"`
}
type AdminAuditSecurityResult struct {
	Items          []AdminAuditAggregate `json:"items"`
	LastRecordedAt *time.Time            `json:"last_recorded_at"`
	TotalEvents    int64                 `json:"total_events"`
	Limit          int                   `json:"limit"`
	Offset         int                   `json:"offset"`
}
