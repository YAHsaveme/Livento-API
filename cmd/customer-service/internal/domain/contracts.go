package domain

import (
	"context"
	"errors"
)

var (
	ErrNotFound          = errors.New("resource not found")
	ErrForbidden         = errors.New("access denied")
	ErrInvalidInput      = errors.New("invalid input")
	ErrProviderDisabled  = errors.New("payment provider is not configured")
	ErrAssistantDisabled = errors.New("support assistant is not configured")
	ErrInvalidSignature  = errors.New("invalid payment signature")
)

type Repository interface {
	ListActivePlans(ctx context.Context) ([]ServicePlan, error)
	ListEntitlementDefinitions(ctx context.Context) ([]EntitlementDefinition, error)
	GetActivePlanByCode(ctx context.Context, code string) (*ServicePlan, error)
	CreateInquiry(ctx context.Context, inquiry *Inquiry) error
	CreateConversation(ctx context.Context, conversation *Conversation, firstMessage *SupportMessage) error
	AuthorizeConversation(ctx context.Context, conversationID string, tokenHash []byte) (bool, error)
	AddSupportMessage(ctx context.Context, message *SupportMessage) error
	ListSupportMessages(ctx context.Context, conversationID string, limit int) ([]SupportMessage, error)
	CheckTenantMembership(ctx context.Context, tenantID, userID string) (bool, error)
	GetPaymentOrderByIdempotency(ctx context.Context, tenantID, key string) (*PaymentOrder, error)
	CreatePaymentOrder(ctx context.Context, order *PaymentOrder) error
	SetPaymentCheckout(ctx context.Context, orderID, checkoutURL string) error
	SetPaymentFailed(ctx context.Context, orderID string) error
	GetPaymentOrder(ctx context.Context, tenantID, orderID string) (*PaymentOrder, error)
	ApplyPaymentCallback(ctx context.Context, callback PaymentCallback) (*PaymentOrder, error)
	GetSubscription(ctx context.Context, tenantID string) (*Subscription, error)
	ConsumeEntitlement(ctx context.Context, tenantID, entitlementKey, eventKey string, quantity int64) (*EntitlementConsumption, error)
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
	CreateCheckout(ctx context.Context, request PaymentRequest) (string, error)
	ParseAndVerifyCallback(payload []byte) (*PaymentCallback, error)
	Enabled() bool
}

type InquiryNotifier interface {
	Notify(ctx context.Context, inquiry Inquiry) error
}
