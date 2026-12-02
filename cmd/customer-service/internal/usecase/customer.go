package usecase

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

var (
	phonePattern       = regexp.MustCompile(`^[0-9+(). -]{8,24}$`)
	idempotencyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)
	planCodePattern    = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,49}$`)
	entitlementPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,79}$`)
)

type Config struct {
	PublicWebURL string
	PublicAPIURL string
	CheckoutTTL  time.Duration
	// CheckoutProviders lists the providers that may create NEW checkouts. A provider missing here
	// is still verified and settled for links it already issued: switching a provider off must
	// never strand a customer who already paid.
	CheckoutProviders       map[string]bool
	DefaultCheckoutProvider string
	ProviderPublicConfig    map[string]domain.PaymentProviderPublicConfig

	GrantMaxAttempts  int           // attempts before a grant is parked as failed (default 8)
	GrantRetryBase    time.Duration // first retry delay, doubled per attempt (default 30s)
	GrantRetryMax     time.Duration // cap of the retry delay (default 15m)
	ReconcileWindow   time.Duration // how far back unsettled orders are checked (default 7 days)
	ReconcileMinGap   time.Duration // minimum time between two checks of one order (default 2m)
	WorkerInterval    time.Duration // tick of the background worker (default 15s)
	GrantClaimTimeout time.Duration // lease on a claimed grant (default 60s)

	// ApprovedBeneficiaries are the operator-approved receiving accounts (normalized, see domain.NormalizeAccount),
	// from LIVENTO_FINANCE_APPROVED_BENEFICIARY_ACCOUNTS. Empty = every movement is recorded as "unknown" (OC3 ADR-001).
	ApprovedBeneficiaries map[string]bool
}

// reviewRecorder is implemented by the PostgreSQL repository; test doubles may omit it.
type reviewRecorder interface {
	RecordReviewItem(ctx context.Context, kind, dedupeKey, provider, providerOrderID, reference string, amount int64, detail map[string]any) error
}

// payosFirstOrderCode is the first value of payos_order_code_seq (migration 000054). A signed success below it is not
// one of our orders (PayOS's webhook registration probe uses small codes) and is not worth an operator's review.
const payosFirstOrderCode = 100_000_000

type CustomerUsecase struct {
	repository domain.Repository
	assistant  domain.Assistant
	providers  map[string]domain.PaymentProvider
	notifier   domain.InquiryNotifier
	credits    domain.CreditGranter
	wallet     domain.UnitWalletGranter
	config     Config
}

// NewCustomerUsecase wires the payment providers by name (momo, payos).
func NewCustomerUsecase(repository domain.Repository, assistant domain.Assistant, providers map[string]domain.PaymentProvider, notifier domain.InquiryNotifier, config Config) *CustomerUsecase {
	if config.CheckoutTTL <= 0 {
		config.CheckoutTTL = 15 * time.Minute
	}
	if config.GrantMaxAttempts <= 0 {
		config.GrantMaxAttempts = 8
	}
	if config.GrantRetryBase <= 0 {
		config.GrantRetryBase = 30 * time.Second
	}
	if config.GrantRetryMax <= 0 {
		config.GrantRetryMax = 15 * time.Minute
	}
	if config.ReconcileWindow <= 0 {
		config.ReconcileWindow = 7 * 24 * time.Hour
	}
	if config.ReconcileMinGap <= 0 {
		config.ReconcileMinGap = 2 * time.Minute
	}
	if config.WorkerInterval <= 0 {
		config.WorkerInterval = 15 * time.Second
	}
	if config.GrantClaimTimeout <= 0 {
		config.GrantClaimTimeout = 60 * time.Second
	}
	if providers == nil {
		providers = map[string]domain.PaymentProvider{}
	}
	return &CustomerUsecase{repository: repository, assistant: assistant, providers: providers, notifier: notifier, config: config}
}

// WithCreditGranter installs the Live Credit delivery client (usage-service).
func (u *CustomerUsecase) WithCreditGranter(granter domain.CreditGranter) *CustomerUsecase {
	u.credits = granter
	// The same usage-service client also delivers the photo and video unit lots; a granter without it leaves
	// orders that carry units pending (never partly granted and marked done).
	u.wallet, _ = granter.(domain.UnitWalletGranter)
	return u
}

func (u *CustomerUsecase) ListPlans(ctx context.Context) ([]domain.ServicePlan, error) {
	plans, err := u.repository.ListActivePlans(ctx)
	if err != nil {
		return nil, err
	}
	for index := range plans {
		plans[index] = enrichPlan(plans[index])
	}
	return plans, nil
}

// ListTopups lists the minutes-only packs.
func (u *CustomerUsecase) ListTopups(ctx context.Context) ([]domain.ServicePlan, error) {
	topups, err := u.repository.ListActiveTopups(ctx)
	if err != nil {
		return nil, err
	}
	for index := range topups {
		topups[index] = enrichPlan(topups[index])
	}
	return topups, nil
}

func (u *CustomerUsecase) GetPlanCatalog(ctx context.Context) (*domain.PlanCatalog, error) {
	plans, err := u.ListPlans(ctx)
	if err != nil {
		return nil, err
	}
	definitions, err := u.repository.ListEntitlementDefinitions(ctx)
	if err != nil {
		return nil, err
	}
	return &domain.PlanCatalog{Plans: plans, Entitlements: definitions}, nil
}

type ConsumeEntitlementInput struct {
	TenantID       string `json:"tenant_id"`
	EntitlementKey string `json:"entitlement_key"`
	EventKey       string `json:"event_key"`
	Quantity       int64  `json:"quantity"`
}

func (u *CustomerUsecase) ConsumeEntitlement(
	ctx context.Context,
	input ConsumeEntitlementInput,
) (*domain.EntitlementConsumption, error) {
	input.TenantID = clean(input.TenantID)
	input.EntitlementKey = strings.ToLower(clean(input.EntitlementKey))
	input.EventKey = clean(input.EventKey)
	if _, err := uuid.Parse(input.TenantID); err != nil ||
		!entitlementPattern.MatchString(input.EntitlementKey) ||
		!idempotencyPattern.MatchString(input.EventKey) ||
		input.Quantity < 1 || input.Quantity > 1_000_000 {
		return nil, domain.ErrInvalidInput
	}
	return u.repository.ConsumeEntitlement(
		ctx, input.TenantID, input.EntitlementKey, input.EventKey, input.Quantity,
	)
}

type InquiryInput struct {
	FullName string `json:"full_name"`
	Email    string `json:"email"`
	Phone    string `json:"phone"`
	Company  string `json:"company"`
	Topic    string `json:"topic"`
	Message  string `json:"message"`
	Source   string `json:"source"`
}

func (u *CustomerUsecase) CreateInquiry(ctx context.Context, userID *string, input InquiryInput) (*domain.Inquiry, error) {
	inquiry := &domain.Inquiry{
		UserID: userID, FullName: clean(input.FullName), Email: strings.ToLower(clean(input.Email)),
		Phone: clean(input.Phone), Company: clean(input.Company), Topic: clean(input.Topic),
		Message: clean(input.Message), Source: clean(input.Source),
	}
	if inquiry.Source == "" {
		inquiry.Source = "website"
	}
	if len(inquiry.FullName) < 2 || len(inquiry.FullName) > 120 || !validEmail(inquiry.Email) ||
		len(inquiry.Company) > 160 || len(inquiry.Topic) < 2 || len(inquiry.Topic) > 120 ||
		len(inquiry.Message) < 10 || len(inquiry.Message) > 4000 {
		return nil, domain.ErrInvalidInput
	}
	if inquiry.Phone != "" && !phonePattern.MatchString(inquiry.Phone) {
		return nil, domain.ErrInvalidInput
	}
	if inquiry.Source != "website" && inquiry.Source != "pricing" && inquiry.Source != "chat" {
		return nil, domain.ErrInvalidInput
	}
	if err := u.repository.CreateInquiry(ctx, inquiry); err != nil {
		return nil, err
	}
	if u.notifier != nil {
		_ = u.notifier.Notify(ctx, *inquiry)
	}
	return inquiry, nil
}

type ConversationInput struct {
	FullName string `json:"full_name"`
	Email    string `json:"email"`
	Message  string `json:"message"`
}

func (u *CustomerUsecase) StartConversation(ctx context.Context, userID *string, input ConversationInput) (*domain.SupportSession, error) {
	message := clean(input.Message)
	email := strings.ToLower(clean(input.Email))
	if len(message) < 2 || len(message) > 1500 || (email != "" && !validEmail(email)) || len(clean(input.FullName)) > 120 {
		return nil, domain.ErrInvalidInput
	}
	token, hash, err := newAccessToken()
	if err != nil {
		return nil, err
	}
	conversation := &domain.Conversation{UserID: userID, GuestTokenHash: hash, FullName: clean(input.FullName), Email: email}
	first := &domain.SupportMessage{Role: "customer", Content: message}
	if err := u.repository.CreateConversation(ctx, conversation, first); err != nil {
		return nil, err
	}
	answer, handoff := u.answer(ctx, message, []domain.SupportMessage{*first})
	answer.ConversationID = conversation.ID
	if err := u.repository.AddSupportMessage(ctx, answer); err != nil {
		return nil, err
	}
	return &domain.SupportSession{
		ConversationID: conversation.ID, AccessToken: token,
		Messages: []domain.SupportMessage{*first, *answer}, HumanHandoffRequired: handoff,
	}, nil
}

func (u *CustomerUsecase) ReplyConversation(ctx context.Context, conversationID, accessToken, content string) (*domain.SupportSession, error) {
	content = clean(content)
	if _, err := uuid.Parse(conversationID); err != nil || len(content) < 2 || len(content) > 1500 {
		return nil, domain.ErrInvalidInput
	}
	hash := sha256.Sum256([]byte(strings.TrimSpace(accessToken)))
	allowed, err := u.repository.AuthorizeConversation(ctx, conversationID, hash[:])
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.ErrForbidden
	}
	question := &domain.SupportMessage{ConversationID: conversationID, Role: "customer", Content: content}
	if err := u.repository.AddSupportMessage(ctx, question); err != nil {
		return nil, err
	}
	history, err := u.repository.ListSupportMessages(ctx, conversationID, 12)
	if err != nil {
		return nil, err
	}
	answer, handoff := u.answer(ctx, content, history)
	answer.ConversationID = conversationID
	if err := u.repository.AddSupportMessage(ctx, answer); err != nil {
		return nil, err
	}
	return &domain.SupportSession{ConversationID: conversationID, Messages: []domain.SupportMessage{*question, *answer}, HumanHandoffRequired: handoff}, nil
}

func (u *CustomerUsecase) answer(ctx context.Context, question string, history []domain.SupportMessage) (*domain.SupportMessage, bool) {
	plans, err := u.repository.ListActivePlans(ctx)
	if err != nil || u.assistant == nil {
		return unavailableAssistantMessage(), true
	}
	response, err := u.assistant.Reply(ctx, domain.AssistantRequest{Question: question, Plans: plans, History: history})
	if err != nil || response == nil || clean(response.Content) == "" {
		return unavailableAssistantMessage(), true
	}
	return &domain.SupportMessage{Role: "assistant", Content: clean(response.Content), Provider: response.Provider, Model: response.Model}, false
}

func unavailableAssistantMessage() *domain.SupportMessage {
	return &domain.SupportMessage{
		Role: "assistant", Provider: "system",
		Content: "Trợ lý AI hiện chưa thể trả lời bằng dữ liệu đã xác minh. Bạn vui lòng gửi yêu cầu tư vấn, đội ngũ LIVENTO sẽ tiếp nhận và phản hồi qua thông tin liên hệ bạn cung cấp.",
	}
}

type CheckoutInput struct {
	PlanCode string `json:"plan_code"`
	Provider string `json:"provider"`
}

func (u *CustomerUsecase) CreateCheckout(ctx context.Context, tenantID, userID, idempotencyKey string, input CheckoutInput) (*domain.CheckoutSession, error) {
	tenantID, userID, idempotencyKey = clean(tenantID), clean(userID), clean(idempotencyKey)
	input.PlanCode, input.Provider = strings.ToLower(clean(input.PlanCode)), strings.ToLower(clean(input.Provider))
	if _, err := uuid.Parse(tenantID); err != nil {
		return nil, domain.ErrInvalidInput
	}
	if _, err := uuid.Parse(userID); err != nil || !idempotencyPattern.MatchString(idempotencyKey) || !planCodePattern.MatchString(input.PlanCode) || input.Provider == "" {
		return nil, domain.ErrInvalidInput
	}
	allowed, err := u.repository.CheckTenantMembership(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.ErrForbidden
	}
	existing, err := u.repository.GetPaymentOrderByIdempotency(ctx, tenantID, idempotencyKey)
	if err == nil {
		if existing.TenantID != tenantID || existing.UserID != userID {
			return nil, domain.ErrForbidden
		}
		if existing.Provider != input.Provider {
			return nil, domain.ErrInvalidInput
		}
		// A failed, expired or cancelled order has no usable link: the client starts over with a new key.
		if existing.Status == domain.PaymentFailed || existing.Status == domain.PaymentExpired ||
			existing.Status == domain.PaymentCancelled || existing.CheckoutURL == "" {
			return nil, domain.ErrInvalidInput
		}
		return checkoutFromOrder(existing), nil
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	provider, ok := u.providers[input.Provider]
	if !ok || !u.providerCapability(input.Provider, provider).CheckoutAvailable {
		return nil, domain.ErrProviderDisabled
	}
	plan, order, err := u.createPaymentOrder(ctx, tenantID, userID, idempotencyKey, input)
	if errors.Is(err, domain.ErrPlanChanged) {
		// The plan was edited between our read and the insert: nothing was written. Read it again, once.
		plan, order, err = u.createPaymentOrder(ctx, tenantID, userID, idempotencyKey, input)
	}
	if err != nil {
		return nil, err
	}
	providerOrderID := order.ProviderOrderID
	redirectURL, err := addQuery(u.config.PublicWebURL+"/thanh-toan/ket-qua", "livento_order_id", order.ID)
	cancelURL, cancelErr := addQuery(u.config.PublicWebURL+"/thanh-toan/ket-qua", "livento_order_id", order.ID)
	if cancelErr == nil {
		cancelURL, cancelErr = addQuery(cancelURL, "status", "cancel")
	}
	if err != nil || cancelErr != nil || !isHTTPSURL(redirectURL) || !isHTTPSURL(u.config.PublicAPIURL) {
		_ = u.repository.SetPaymentFailed(ctx, order.ID)
		return nil, domain.ErrInvalidInput
	}
	link, err := provider.CreateCheckout(ctx, domain.PaymentRequest{
		OrderID: providerOrderID, RequestID: uuid.NewString(), AmountVND: plan.AmountVND,
		OrderInfo: "LIVENTO - " + plan.Name, RedirectURL: redirectURL, CancelURL: cancelURL,
		IPNURL:    strings.TrimRight(u.config.PublicAPIURL, "/") + "/api/v1/customer/payments/" + input.Provider + "/ipn",
		ExpiresAt: order.ExpiresAt,
	})
	if err != nil {
		_ = u.repository.SetPaymentFailed(ctx, order.ID)
		return nil, err
	}
	if !trustedCheckoutURL(link.URL, NormalizeProviderPublicConfig(u.config.ProviderPublicConfig[input.Provider]).CheckoutHostSuffixes) {
		_ = u.repository.SetPaymentFailed(ctx, order.ID)
		return nil, domain.ErrProviderDisabled
	}
	order.CheckoutURL = link.URL
	if err := u.repository.SetPaymentCheckout(ctx, order.ID, link.URL, link.PaymentLinkID); err != nil {
		return nil, err
	}
	return checkoutFromOrder(order), nil
}

// createPaymentOrder reads the active plan and writes the pending order frozen from it. The repository
// refuses (ErrPlanChanged) when the plan changed after the read, so the order never mixes two plan states.
func (u *CustomerUsecase) createPaymentOrder(ctx context.Context, tenantID, userID, idempotencyKey string, input CheckoutInput) (*domain.ServicePlan, *domain.PaymentOrder, error) {
	plan, err := u.repository.GetActivePlanByCode(ctx, input.PlanCode)
	if err != nil {
		return nil, nil, err
	}
	if !plan.CheckoutEnabled || plan.AmountVND < 1_000 {
		return nil, nil, domain.ErrInvalidInput
	}
	now := time.Now().UTC()
	providerOrderID, err := u.newProviderOrderID(ctx, input.Provider)
	if err != nil {
		return nil, nil, err
	}
	orderID := uuid.NewString()
	order := &domain.PaymentOrder{
		ID: orderID, TenantID: tenantID, UserID: userID, PlanID: plan.ID, PlanCode: plan.Code,
		Provider: input.Provider, ProviderOrderID: providerOrderID, IdempotencyKey: idempotencyKey,
		AmountVND: plan.AmountVND, ExpiresAt: now.Add(u.config.CheckoutTTL),
		PlanCatalogVersion: plan.CatalogVersion, ProductKind: plan.ProductKind, CreditValiditySeconds: plan.CreditValiditySeconds,
	}
	// What this purchase delivers (minutes and units) is frozen on the order NOW (never re-read from the plan),
	// with a fixed grant key and reason, so every retry sends exactly the same grant.
	if plan.LiveCreditMinutes != nil && *plan.LiveCreditMinutes > 0 {
		order.CreditGrantMS = int64(*plan.LiveCreditMinutes) * 60_000
	}
	order.PhotoUnits, order.VideoUnits = plan.PhotoUnits, plan.VideoUnits
	if order.CreditGrantMS > 0 || order.PhotoUnits > 0 || order.VideoUnits > 0 {
		// One key for both grants: they live in different wallets (tables), so the same key cannot collide.
		order.GrantKey = "order:" + orderID
		order.GrantReason = "plan purchase" // the ledger keeps 64 characters; the order id is the basis ref
	}
	if err := u.repository.CreatePaymentOrder(ctx, order); err != nil {
		return nil, nil, err
	}
	return plan, order, nil
}

// samePaymentLink requires the signed webhook link id and the provider's lookup link id to be present
// and equal, and equal to the link saved at checkout when one was saved.
func samePaymentLink(saved, webhook, lookup string) bool {
	if webhook == "" || lookup == "" || webhook != lookup {
		return false
	}
	return saved == "" || saved == webhook
}

func (u *CustomerUsecase) checkoutAllowed(provider string) bool {
	return u.config.CheckoutProviders[provider]
}

// newProviderOrderID returns the provider-side order id: a unique decimal orderCode for PayOS
// (it must be an integer), an opaque string for MoMo.
func (u *CustomerUsecase) newProviderOrderID(ctx context.Context, provider string) (string, error) {
	if provider == domain.PaymentProviderPayOS {
		code, err := u.repository.NextPayOSOrderCode(ctx)
		if err != nil {
			return "", err
		}
		return strconv.FormatInt(code, 10), nil
	}
	return "LIVENTO" + strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", ""))[:24], nil
}

// HandleCallback verifies and applies one provider callback. A successful payment is first
// CONFIRMED with the provider when the provider supports lookups (so a forged or replayed
// envelope cannot settle an order), then settles the order once; the credit grant follows.
func (u *CustomerUsecase) HandleCallback(ctx context.Context, providerName string, payload []byte) (*domain.SettlementResult, error) {
	provider, ok := u.providers[providerName]
	if !ok || provider == nil {
		return nil, domain.ErrProviderDisabled
	}
	callback, err := provider.ParseAndVerifyCallback(payload)
	if err != nil {
		return nil, err
	}
	// Identify the order FIRST: a correctly signed callback for no known order (the provider's
	// registration probe) is acknowledged without asking the provider anything.
	existing, err := u.repository.FindPaymentOrderByProvider(ctx, providerName, callback.ProviderOrderID)
	if errors.Is(err, domain.ErrNotFound) {
		if providerName == domain.PaymentProviderPayOS {
			// A signed success for an order code we issued but cannot find is real money with no order: keep it.
			if code, convErr := strconv.ParseInt(callback.ProviderOrderID, 10, 64); convErr == nil && code >= payosFirstOrderCode && callback.ResultCode == 0 {
				if rec, ok := u.repository.(reviewRecorder); ok {
					_ = rec.RecordReviewItem(ctx, "unknown_order", "unknown_order:"+providerName+":"+callback.EventKey, providerName,
						callback.ProviderOrderID, callback.ProviderTransactionID, callback.AmountVND, map[string]any{"reason": "signed success for an unknown order code"})
				}
			}
			return nil, domain.ErrIgnoredCallback
		}
		return nil, err
	}
	callback.Evidence.BeneficiaryMatch = domain.MatchBeneficiary(callback.Evidence.BeneficiaryAccount, u.config.ApprovedBeneficiaries)
	if err != nil {
		return nil, err
	}
	if callback.ResultCode == 0 {
		if lookup, ok := provider.(domain.PaymentLookup); ok {
			confirmed, err := lookup.LookupPayment(ctx, callback.ProviderOrderID)
			if err != nil || confirmed == nil || !confirmed.Paid || confirmed.AmountVND != callback.AmountVND ||
				!samePaymentLink(existing.ProviderPaymentLinkID, callback.PaymentLinkID, confirmed.PaymentLinkID) {
				return nil, domain.ErrPaymentUnconfirmed
			}
		}
	}
	result, err := u.repository.ApplyPaymentCallback(ctx, *callback)
	if err != nil {
		return nil, err
	}
	if result.Settled {
		u.deliverCreditBestEffort(ctx, result.Order)
	}
	return result, nil
}

// HandleMoMoCallback is kept for the MoMo IPN route.
func (u *CustomerUsecase) HandleMoMoCallback(ctx context.Context, payload []byte) (*domain.PaymentOrder, error) {
	result, err := u.HandleCallback(ctx, domain.PaymentProviderMoMo, payload)
	if err != nil {
		return nil, err
	}
	return result.Order, nil
}

func (u *CustomerUsecase) GetPaymentOrder(ctx context.Context, tenantID, userID, orderID string) (*domain.PaymentOrder, error) {
	tenantID, userID, orderID = clean(tenantID), clean(userID), clean(orderID)
	if !validUUIDs(tenantID, userID, orderID) {
		return nil, domain.ErrInvalidInput
	}
	allowed, err := u.repository.CheckTenantMembership(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.ErrForbidden
	}
	return u.repository.GetPaymentOrder(ctx, tenantID, orderID)
}

func (u *CustomerUsecase) GetSubscription(ctx context.Context, tenantID, userID string) (*domain.Subscription, error) {
	tenantID, userID = clean(tenantID), clean(userID)
	if !validUUIDs(tenantID, userID) {
		return nil, domain.ErrInvalidInput
	}
	allowed, err := u.repository.CheckTenantMembership(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.ErrForbidden
	}
	subscription, err := u.repository.GetSubscription(ctx, tenantID)
	if err == nil {
		return subscription, nil
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	freePlan, planErr := u.repository.GetActivePlanByCode(ctx, "free")
	if planErr != nil {
		return nil, planErr
	}
	now := time.Now().UTC()
	return &domain.Subscription{
		TenantID: tenantID, PlanCode: freePlan.Code, PlanCatalogVersion: freePlan.CatalogVersion,
		Status: "active", Provider: "livento", UpdatedAt: now,
		PlanSnapshot: map[string]interface{}{
			"code": freePlan.Code, "name": freePlan.Name, "amount_vnd": freePlan.AmountVND,
			"original_amount_vnd":  freePlan.OriginalAmountVND,
			"billing_period_unit":  freePlan.BillingPeriodUnit,
			"billing_period_count": freePlan.BillingPeriodCount,
			"benefit_groups":       freePlan.BenefitGroups,
		},
		EntitlementsSnapshot: freePlan.Entitlements,
	}, nil
}

func enrichPlan(plan domain.ServicePlan) domain.ServicePlan {
	if plan.OriginalAmountVND < plan.AmountVND {
		plan.OriginalAmountVND = plan.AmountVND
	}
	plan.DiscountAmountVND = plan.OriginalAmountVND - plan.AmountVND
	if plan.OriginalAmountVND > 0 && plan.DiscountAmountVND > 0 {
		plan.DiscountPercent = float64(plan.DiscountAmountVND) * 100 / float64(plan.OriginalAmountVND)
	}
	if plan.Features == nil {
		plan.Features = []string{}
	}
	if plan.BenefitGroups == nil {
		plan.BenefitGroups = []domain.BenefitGroup{}
	}
	if plan.Entitlements == nil {
		plan.Entitlements = map[string]interface{}{}
	}
	return plan
}

func checkoutFromOrder(order *domain.PaymentOrder) *domain.CheckoutSession {
	return &domain.CheckoutSession{OrderID: order.ID, Provider: order.Provider, CheckoutURL: order.CheckoutURL, AmountVND: order.AmountVND, Currency: order.Currency, ExpiresAt: order.ExpiresAt}
}

func newAccessToken() (string, []byte, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	return token, hash[:], nil
}

func validEmail(value string) bool {
	address, err := mail.ParseAddress(value)
	return err == nil && strings.EqualFold(address.Address, value) && len(value) <= 254
}

func clean(value string) string {
	return strings.TrimSpace(strings.ReplaceAll(value, "\x00", ""))
}

func addQuery(rawURL, key, value string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	query := parsed.Query()
	query.Set(key, value)
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func isHTTPSURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil
}

func validUUIDs(values ...string) bool {
	for _, value := range values {
		if _, err := uuid.Parse(value); err != nil {
			return false
		}
	}
	return true
}

func WrapInvalid(field string) error {
	return fmt.Errorf("%w: %s", domain.ErrInvalidInput, field)
}
