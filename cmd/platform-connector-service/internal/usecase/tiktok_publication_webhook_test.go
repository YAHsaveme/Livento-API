package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/tiktok"
	"strconv"
	"testing"
	"time"
)

type publicationWebhookRepo struct {
	recoveringTikTokRepo
	publication *domain.TikTokPublication
	applied     []domain.TikTokPublicationWebhook
	bound       *domain.WebhookEventOwnership
}

func (r *publicationWebhookRepo) GetTikTokPublicationByAccountPublishID(_ context.Context, account, publish string) (*domain.TikTokPublication, error) {
	if r.publication == nil || r.publication.ExternalAccountID != account || r.publication.PublishID != publish {
		return nil, domain.ErrPublicationNotFound
	}
	return r.publication, nil
}
func (r *publicationWebhookRepo) ApplyTikTokPublicationWebhook(_ context.Context, e domain.TikTokPublicationWebhook) error {
	if r.publication == nil {
		return domain.ErrPublicationNotFound
	}
	r.applied = append(r.applied, e)
	return nil
}
func (r *publicationWebhookRepo) BindWebhookEventOwner(_ context.Context, _ domain.WebhookEventClaim, owner domain.WebhookEventOwnership) error {
	r.bound = &owner
	return nil
}

func TestTikTokPublicationWebhookResolvesReceiptAndRetriesEarlyArrival(t *testing.T) {
	repo := &publicationWebhookRepo{recoveringTikTokRepo: *recoveryRepo()}
	repo.claims = nil
	processor := newWebhookProcessor(repo, nil, nil, fixedClock{}, nil)
	payload := tiktok.WebhookPayload{Event: tiktok.EventPostPublishComplete, UserOpenID: "account", CreateTime: fixedClock{}.Now().Unix(), Content: `{"publish_id":"receipt","publish_type":"DIRECT_POST"}`}
	if err := processor.processTikTok(t.Context(), payload); !errors.Is(err, domain.ErrPublicationNotFound) {
		t.Fatalf("missing mapping did not fail durably: %v", err)
	}
	if len(repo.applied) != 0 || len(repo.events) != 1 {
		t.Fatal("unknown receipt applied or not retained")
	}
	repo.publication = &domain.TikTokPublication{TenantID: "owner-tenant", ConnectionID: "owner-connection", ExternalAccountID: "account", PublishID: "receipt"}
	repo.claims = []*domain.WebhookReplayClaim{{Event: repo.events[0], Claim: domain.WebhookEventClaim{EventID: "recovery", ClaimToken: "claim", Attempt: 2}}}
	worker, _ := NewTikTokWebhookRecovery(repo, nil, DefaultTikTokWebhookRecoveryOptions(), fixedClock{})
	if err := worker.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(repo.applied) != 1 || repo.bound == nil || repo.bound.TenantID != "owner-tenant" || repo.bound.PlatformConnectionID != "owner-connection" || repo.webhookStates["recovery"].status != domain.WebhookProcessingProcessed {
		t.Fatalf("recovery did not bind exact receipt owner: %+v", repo.bound)
	}
}

func TestTikTokPublicationWebhookParsesExactIDsAndRejectsMalformedValues(t *testing.T) {
	processor := newWebhookProcessor(&fakePlatformRepo{}, nil, nil, fixedClock{}, nil)
	for _, id := range []string{`7548876543210987654`, `"7548876543210987654"`} {
		payload := tiktok.WebhookPayload{Event: tiktok.EventPostPublishPubliclyAvailable, UserOpenID: "account", CreateTime: fixedClock{}.Now().Unix(), Content: `{"publish_id":"receipt","post_id":` + id + `}`}
		e, err := processor.parseTikTokPublicationWebhook(payload)
		if err != nil || e.PostID != "7548876543210987654" {
			t.Fatalf("post ID precision lost: %+v %v", e, err)
		}
	}
	for _, body := range []string{`null`, `{}`, `{"publish_id":"receipt","post_id":1.1}`, `{"publish_id":"receipt","post_id":-1}`, `{"publish_id":"receipt","post_id":null}`, `{"publish_id":"receipt","post_id":9223372036854775808}`} {
		payload := tiktok.WebhookPayload{Event: tiktok.EventPostPublishPubliclyAvailable, UserOpenID: "account", CreateTime: fixedClock{}.Now().Unix(), Content: body}
		if _, err := processor.parseTikTokPublicationWebhook(payload); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("invalid event accepted: %s %v", body, err)
		}
	}
}

func TestTikTokPublicationWebhookRequiresSignatureAndDeduplicates(t *testing.T) {
	repo := &publicationWebhookRepo{recoveringTikTokRepo: *recoveryRepo(), publication: &domain.TikTokPublication{TenantID: "tenant", ConnectionID: "connection", ExternalAccountID: "account", PublishID: "receipt"}}
	payload := tiktok.WebhookPayload{Event: tiktok.EventPostPublishPubliclyAvailable, UserOpenID: "account", CreateTime: fixedClock{}.Now().Unix(), Content: `{"publish_id":"receipt","post_id":7548876543210987654}`}
	raw, _ := json.Marshal(payload)
	uc := newTestPlatformWebhookUsecase(repo, config.PlatformWebhookConfig{TikTokClientSecret: "test-secret"})
	if err := uc.ReceiveWebhook(t.Context(), domain.PlatformTikTok, nil, raw); !errors.Is(err, domain.ErrWebhookSignatureInvalid) {
		t.Fatalf("unsigned event accepted: %v", err)
	}
	if len(repo.events) != 0 || len(repo.applied) != 0 {
		t.Fatal("unsigned event wrote data")
	}
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	headers := map[string][]string{"TikTok-Signature": {tiktokSignature("test-secret", timestamp, raw)}}
	for range 2 {
		if err := uc.ReceiveWebhook(t.Context(), domain.PlatformTikTok, headers, raw); err != nil {
			t.Fatal(err)
		}
	}
	if len(repo.events) != 1 || len(repo.applied) != 1 || repo.events[0].TenantID != "tenant" || repo.events[0].PlatformConnectionID != "connection" || repo.applied[0].PostID != "7548876543210987654" {
		t.Fatal("signed receipt projection ownership or dedupe failed")
	}
}
