package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

type tiktokMappedOrderRepo struct {
	fakePlatformRepo
	order         *domain.TradeOrder
	updates       int
	created       int
	appliedStatus string
	fulfilledAt   *time.Time
	updateErr     error
}

func (r *tiktokMappedOrderRepo) GetTradeOrderByTradeOrderID(context.Context, string, string) (*domain.TradeOrder, error) {
	if r.order == nil {
		return nil, domain.ErrOrderNotFound
	}
	return r.order, nil
}
func (r *tiktokMappedOrderRepo) CreateTradeOrder(context.Context, *domain.TradeOrder) error {
	r.created++
	return nil
}
func (r *tiktokMappedOrderRepo) UpdateTikTokTradeOrder(_ context.Context, order *domain.TradeOrder, status string, fulfilledAt *time.Time, _ map[string]any) (*domain.TradeOrder, error) {
	r.updates++
	r.appliedStatus = status
	r.fulfilledAt = fulfilledAt
	if r.updateErr != nil {
		return nil, r.updateErr
	}
	return order, nil
}
func mappedTikTokOrderRepo() *tiktokMappedOrderRepo {
	return &tiktokMappedOrderRepo{
		fakePlatformRepo: fakePlatformRepo{connection: &domain.PlatformConnection{ID: "connection", TenantID: "tenant", Platform: domain.PlatformTikTok, ExternalAccountID: "buyer"}},
		order:            &domain.TradeOrder{ID: "order", Platform: domain.PlatformTikTok, TenantID: "tenant", ConnectionID: "connection", InternalOrderID: "internal", TradeOrderID: "trade", IsSandbox: true, Status: domain.OrderStatusPending},
	}
}
func TestTikTokMinisUsesPrepaymentOwnerWhenUserOpenIDIsEmpty(t *testing.T) {
	repo := mappedTikTokOrderRepo()
	processor := newWebhookProcessor(repo, nil, nil, fixedClock{}, nil)
	payload := tiktok.WebhookPayload{Event: tiktok.EventOrderRedeemSuccess, Content: `{"order_id":"internal","trade_order_id":"trade","is_sandbox":true}`}
	if err := processor.processTikTok(t.Context(), payload); err != nil {
		t.Fatal(err)
	}
	if repo.updates != 1 || repo.created != 0 || repo.appliedStatus != domain.OrderStatusSuccess || repo.fulfilledAt == nil {
		t.Fatalf("incorrect order update: %+v", repo)
	}
	if len(repo.events) != 1 || repo.events[0].TenantID != "tenant" || repo.events[0].PlatformConnectionID != "connection" {
		t.Fatalf("owner was not bound from prepayment: %+v", repo.events)
	}
	if err := processor.processTikTok(t.Context(), payload); err != nil {
		t.Fatal(err)
	}
	if repo.updates != 1 {
		t.Fatal("duplicate webhook applied twice")
	}
}
func TestTikTokMinisRejectsUnknownAndMismatchedOrdersWithoutCreatingOne(t *testing.T) {
	cases := map[string]func(*tiktokMappedOrderRepo, *tiktok.WebhookPayload){
		"unknown order":     func(r *tiktokMappedOrderRepo, _ *tiktok.WebhookPayload) { r.order = nil },
		"missing owner":     func(r *tiktokMappedOrderRepo, _ *tiktok.WebhookPayload) { r.order.TenantID = "" },
		"wrong internal ID": func(r *tiktokMappedOrderRepo, _ *tiktok.WebhookPayload) { r.order.InternalOrderID = "other" },
		"wrong provider ID": func(r *tiktokMappedOrderRepo, _ *tiktok.WebhookPayload) { r.order.TradeOrderID = "other" },
		"wrong sandbox":     func(r *tiktokMappedOrderRepo, _ *tiktok.WebhookPayload) { r.order.IsSandbox = false },
		"other platform": func(r *tiktokMappedOrderRepo, _ *tiktok.WebhookPayload) {
			r.connection.Platform = domain.PlatformTikTokShop
		},
		"other buyer":       func(_ *tiktokMappedOrderRepo, p *tiktok.WebhookPayload) { p.UserOpenID = "other-buyer" },
		"missing order IDs": func(_ *tiktokMappedOrderRepo, p *tiktok.WebhookPayload) { p.Content = `{}` },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			repo := mappedTikTokOrderRepo()
			payload := tiktok.WebhookPayload{Event: tiktok.EventOrderRedeemSuccess, Content: `{"order_id":"internal","trade_order_id":"trade","is_sandbox":true}`}
			mutate(repo, &payload)
			err := newWebhookProcessor(repo, nil, nil, fixedClock{}, nil).processTikTok(t.Context(), payload)
			if !errors.Is(err, domain.ErrOrderNotFound) && !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("error=%v", err)
			}
			if repo.updates != 0 || repo.created != 0 {
				t.Fatal("unbound event mutated orders")
			}
			if len(repo.events) != 1 || repo.events[0].TenantID != "" {
				t.Fatalf("unresolved event was not retained without ownership: %+v", repo.events)
			}
		})
	}
}
func TestTikTokRefundDoesNotSetFulfillmentTimeAndRetainsDatabaseFailures(t *testing.T) {
	for _, event := range []string{tiktok.EventOrderRefundSuccess, tiktok.EventOrderRefundTraceback} {
		t.Run(event, func(t *testing.T) {
			repo := mappedTikTokOrderRepo()
			repo.updateErr = errors.New("temporary storage failure")
			payload := tiktok.WebhookPayload{Event: event, Content: `{"order_id":"internal","trade_order_id":"trade","is_sandbox":true,"refund_amount":80}`}
			if err := newWebhookProcessor(repo, nil, nil, fixedClock{}, nil).processTikTok(t.Context(), payload); !errors.Is(err, repo.updateErr) {
				t.Fatalf("error=%v", err)
			}
			if repo.fulfilledAt != nil {
				t.Fatal("refund incorrectly marked order fulfilled")
			}
			state := repo.webhookStates[repo.eventKey(repo.events[0])]
			if state.status != domain.WebhookProcessingFailed {
				t.Fatalf("not retained for retry: %+v", state)
			}
		})
	}
}
