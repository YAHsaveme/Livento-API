package domain

import "time"

const (
	PaymentProviderMoMo = "momo"
	PaymentPending      = "pending"
	PaymentPaid         = "paid"
	PaymentFailed       = "failed"
)

type ServicePlan struct {
	ID                   string                 `json:"id"`
	Code                 string                 `json:"code"`
	Name                 string                 `json:"name"`
	Description          string                 `json:"description"`
	AmountVND            int64                  `json:"amount_vnd"`
	OriginalAmountVND    int64                  `json:"original_amount_vnd"`
	MonthlyEquivalentVND *int64                 `json:"monthly_equivalent_vnd,omitempty"`
	DiscountAmountVND    int64                  `json:"discount_amount_vnd"`
	DiscountPercent      float64                `json:"discount_percent"`
	BillingPeriodMonths  int                    `json:"billing_period_months"`
	BillingPeriodUnit    string                 `json:"billing_period_unit"`
	BillingPeriodCount   int                    `json:"billing_period_count"`
	Features             []string               `json:"features"`
	BenefitGroups        []BenefitGroup         `json:"benefit_groups"`
	Entitlements         map[string]interface{} `json:"entitlements"`
	Badge                string                 `json:"badge"`
	ValueNote            string                 `json:"value_note"`
	CTALabel             string                 `json:"cta_label"`
	CatalogVersion       int                    `json:"catalog_version"`
	Featured             bool                   `json:"featured"`
	CheckoutEnabled      bool                   `json:"checkout_enabled"`
}

type BenefitGroup struct {
	Title string   `json:"title"`
	Items []string `json:"items"`
}

type EntitlementDefinition struct {
	Key             string `json:"key"`
	GroupKey        string `json:"group_key"`
	Label           string `json:"label"`
	Description     string `json:"description"`
	ValueType       string `json:"value_type"`
	Unit            string `json:"unit"`
	EnforcementMode string `json:"enforcement_mode"`
}

type PlanCatalog struct {
	Plans        []ServicePlan           `json:"plans"`
	Entitlements []EntitlementDefinition `json:"entitlements"`
}

type EntitlementConsumption struct {
	TenantID           string    `json:"tenant_id"`
	PlanCode           string    `json:"plan_code"`
	PlanCatalogVersion int       `json:"plan_catalog_version"`
	EntitlementKey     string    `json:"entitlement_key"`
	EventKey           string    `json:"event_key"`
	RequestedQuantity  int64     `json:"requested_quantity"`
	LimitQuantity      int64     `json:"limit_quantity"`
	UsedQuantity       int64     `json:"used_quantity"`
	RemainingQuantity  int64     `json:"remaining_quantity"`
	Allowed            bool      `json:"allowed"`
	PeriodStart        time.Time `json:"period_start"`
	PeriodEnd          time.Time `json:"period_end"`
}

type Inquiry struct {
	ID        string    `json:"id"`
	UserID    *string   `json:"user_id,omitempty"`
	FullName  string    `json:"full_name"`
	Email     string    `json:"email"`
	Phone     string    `json:"phone,omitempty"`
	Company   string    `json:"company,omitempty"`
	Topic     string    `json:"topic"`
	Message   string    `json:"message"`
	Source    string    `json:"source"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

type Conversation struct {
	ID             string    `json:"id"`
	UserID         *string   `json:"user_id,omitempty"`
	GuestTokenHash []byte    `json:"-"`
	FullName       string    `json:"full_name,omitempty"`
	Email          string    `json:"email,omitempty"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

type SupportMessage struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversation_id"`
	Role           string    `json:"role"`
	Content        string    `json:"content"`
	Provider       string    `json:"provider,omitempty"`
	Model          string    `json:"model,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

type SupportSession struct {
	ConversationID       string           `json:"conversation_id"`
	AccessToken          string           `json:"access_token,omitempty"`
	Messages             []SupportMessage `json:"messages"`
	HumanHandoffRequired bool             `json:"human_handoff_required"`
}

type PaymentOrder struct {
	ID                    string     `json:"id"`
	TenantID              string     `json:"tenant_id"`
	UserID                string     `json:"user_id"`
	PlanID                string     `json:"plan_id"`
	PlanCode              string     `json:"plan_code"`
	Provider              string     `json:"provider"`
	ProviderOrderID       string     `json:"provider_order_id"`
	ProviderTransactionID string     `json:"provider_transaction_id,omitempty"`
	IdempotencyKey        string     `json:"-"`
	AmountVND             int64      `json:"amount_vnd"`
	Currency              string     `json:"currency"`
	Status                string     `json:"status"`
	CheckoutURL           string     `json:"checkout_url,omitempty"`
	ExpiresAt             time.Time  `json:"expires_at"`
	PaidAt                *time.Time `json:"paid_at,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
}

type Subscription struct {
	ID                   string                 `json:"id,omitempty"`
	TenantID             string                 `json:"tenant_id"`
	PlanCode             string                 `json:"plan_code"`
	PlanCatalogVersion   int                    `json:"plan_catalog_version"`
	Status               string                 `json:"status"`
	CurrentPeriodStart   *time.Time             `json:"current_period_start,omitempty"`
	CurrentPeriodEnd     *time.Time             `json:"current_period_end,omitempty"`
	Provider             string                 `json:"provider"`
	PlanSnapshot         map[string]interface{} `json:"plan_snapshot"`
	EntitlementsSnapshot map[string]interface{} `json:"entitlements_snapshot"`
	UpdatedAt            time.Time              `json:"updated_at"`
}

type CheckoutSession struct {
	OrderID     string    `json:"order_id"`
	Provider    string    `json:"provider"`
	CheckoutURL string    `json:"checkout_url"`
	AmountVND   int64     `json:"amount_vnd"`
	Currency    string    `json:"currency"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type PaymentRequest struct {
	OrderID     string
	RequestID   string
	AmountVND   int64
	OrderInfo   string
	RedirectURL string
	IPNURL      string
}

type PaymentCallback struct {
	EventKey              string
	ProviderOrderID       string
	ProviderTransactionID string
	AmountVND             int64
	ResultCode            int
	Payload               []byte
}
