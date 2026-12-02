package domain

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound          = errors.New("resource not found")
	ErrForbidden         = errors.New("access denied")
	ErrInvalidInput      = errors.New("invalid input")
	ErrProviderDisabled  = errors.New("payment provider is not configured")
	ErrAssistantDisabled = errors.New("support assistant is not configured")
	ErrInvalidSignature  = errors.New("invalid payment signature")
	// ErrPaymentUnconfirmed means a signed success callback could not be confirmed against the
	// provider (lookup failed or disagreed): the caller must not settle and the provider may retry.
	ErrPaymentUnconfirmed = errors.New("payment could not be confirmed with the provider")
	// ErrIgnoredCallback marks a verified callback that does not concern any order (for example the
	// provider's webhook registration probe). The HTTP layer acknowledges it without effect.
	ErrIgnoredCallback = errors.New("callback does not match an order")
	// ErrPlanChanged means the plan row no longer matches what checkout read (price, units, catalog
	// version, kind or validity): no order was written; read the plan again and retry.
	ErrPlanChanged = errors.New("plan changed during checkout")
)

type Repository interface {
	ListActivePlans(ctx context.Context) ([]ServicePlan, error)
	ListActiveTopups(ctx context.Context) ([]ServicePlan, error)
	ListEntitlementDefinitions(ctx context.Context) ([]EntitlementDefinition, error)
	GetActivePlanByCode(ctx context.Context, code string) (*ServicePlan, error)
	CreateInquiry(ctx context.Context, inquiry *Inquiry) error
	CreateConversation(ctx context.Context, conversation *Conversation, firstMessage *SupportMessage) error
	AuthorizeConversation(ctx context.Context, conversationID string, tokenHash []byte) (bool, error)
	AddSupportMessage(ctx context.Context, message *SupportMessage) error
	ListSupportMessages(ctx context.Context, conversationID string, limit int) ([]SupportMessage, error)
	CheckTenantMembership(ctx context.Context, tenantID, userID string) (bool, error)
	NextPayOSOrderCode(ctx context.Context) (int64, error)
	GetPaymentOrderByIdempotency(ctx context.Context, tenantID, key string) (*PaymentOrder, error)
	CreatePaymentOrder(ctx context.Context, order *PaymentOrder) error
	SetPaymentCheckout(ctx context.Context, orderID, checkoutURL, paymentLinkID string) error
	SetPaymentFailed(ctx context.Context, orderID string) error
	GetPaymentOrder(ctx context.Context, tenantID, orderID string) (*PaymentOrder, error)
	// FindPaymentOrderByProvider finds an order by the provider-side id (ErrNotFound when none).
	FindPaymentOrderByProvider(ctx context.Context, provider, providerOrderID string) (*PaymentOrder, error)
	// ApplyPaymentCallback applies one verified provider callback. A successful payment settles
	// the ORDER exactly once (see SettlementResult); events after that never act again.
	ApplyPaymentCallback(ctx context.Context, callback PaymentCallback) (*SettlementResult, error)
	GetSubscription(ctx context.Context, tenantID string) (*Subscription, error)
	ConsumeEntitlement(ctx context.Context, tenantID, entitlementKey, eventKey string, quantity int64) (*EntitlementConsumption, error)

	// Credit grant delivery. Claims set a short lease so two workers never grant the same order at
	// the same time (a repeat is harmless anyway: the grant key is idempotent).
	ClaimCreditGrant(ctx context.Context, orderID string, lease time.Duration) (*PaymentOrder, error)
	ClaimDueCreditGrants(ctx context.Context, limit int, lease time.Duration) ([]PaymentOrder, error)
	MarkCreditGranted(ctx context.Context, orderID string) error
	MarkCreditGrantAttempt(ctx context.Context, orderID string, failed bool, next time.Time) error
	// ResetCreditGrantForRetry lets an operator resume a failed grant (same key, same payload) and
	// records WHO asked, atomically with the reset.
	ResetCreditGrantForRetry(ctx context.Context, orderID, operator string) error

	// Expiry and reconciliation of orders whose webhook never arrived.
	ExpirePendingOrders(ctx context.Context, now time.Time) (int64, error)
	ClaimOrdersToReconcile(ctx context.Context, provider string, window, minGap time.Duration, limit int) ([]PaymentOrder, error)
}

type AssistantRequest struct {
	Question string
	Plans    []ServicePlan
	History  []SupportMessage
}

type AssistantResponse struct {
	Content  string
	Provider string
	Model    string
}

type Assistant interface {
	Reply(ctx context.Context, request AssistantRequest) (*AssistantResponse, error)
}

type PaymentProvider interface {
	CreateCheckout(ctx context.Context, request PaymentRequest) (CheckoutLink, error)
	ParseAndVerifyCallback(payload []byte) (*PaymentCallback, error)
	Enabled() bool
}

// PaymentLookup is implemented by providers that can be asked whether an order was paid. It backs
// the mandatory confirmation after a webhook and the reconciliation of lost webhooks.
type PaymentLookup interface {
	// LookupPayment reports the paid state of a provider order. Paid is true only when the
	// provider says the full amount was received.
	LookupPayment(ctx context.Context, providerOrderID string) (*PaymentLookupResult, error)
}

type PaymentLookupResult struct {
	Paid          bool
	AmountVND     int64
	PaymentLinkID string
	Reference     string
	// Evidence of the paying transaction as the authenticated lookup reports it (time, receiving and paying accounts).
	Evidence SettlementEvidence
}

// CreditGrantRequest is the immutable payload frozen on the order at checkout.
type CreditGrantRequest struct {
	AvailableAt *time.Time
	ExpiresAt   *time.Time
	TenantID    string
	AmountMS    int64
	Actor       string
	Reason      string
	Key         string
	OrderID     string
}

// CreditGranter delivers Live Credit. Granting the same request twice is a no-op (replayed).
type CreditGranter interface {
	Grant(ctx context.Context, request CreditGrantRequest) (replayed bool, err error)
}

// UnitWalletGrantRequest is one typed unit lot (photo or video) of an order, frozen like CreditGrantRequest.
type UnitWalletGrantRequest struct {
	AvailableAt *time.Time
	ExpiresAt   *time.Time
	Kind        string // "photo" or "video"
	TenantID    string
	Amount      int64
	Actor       string
	Reason      string
	Key         string
	OrderID     string
}

// UnitWalletGranter delivers one unit lot. Granting the same key and kind twice is a no-op (replayed).
type UnitWalletGranter interface {
	GrantWallet(ctx context.Context, request UnitWalletGrantRequest) (replayed bool, err error)
}

type InquiryNotifier interface {
	Notify(ctx context.Context, inquiry Inquiry) error
}
