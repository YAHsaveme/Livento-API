package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
)

func TestFacebookWebhookBatchSeparatesTenantsAndRebatching(t *testing.T) {
	repo := &fakePlatformRepo{tokensByOpenID: map[string]*domain.StoredConnectionTokens{
		"page-a": {TenantID: "tenant-a", ConnectionID: "connection-a"},
		"page-b": {TenantID: "tenant-b", ConnectionID: "connection-b"},
	}}
	uc := newTestPlatformWebhookUsecase(repo, config.PlatformWebhookConfig{FacebookAppSecret: "secret"})
	body := `{"object":"page","entry":[{"id":"page-a","time":1,"changes":[{"field":"feed","value":{"message":"private-a"}},{"field":"live_videos","value":{"id":"live-a"}}]},{"id":"page-b","time":1,"changes":[{"field":"feed","value":{"message":"private-b"}}]}]}`
	if err := receiveFacebookTestBody(uc, body); err != nil {
		t.Fatal(err)
	}
	if len(repo.events) != 3 {
		t.Fatalf("got %d receipts, want 3", len(repo.events))
	}
	for _, event := range repo.events {
		owner := repo.tokensByOpenID[event.UserOpenID]
		if event.TenantID != owner.TenantID || event.PlatformConnectionID != owner.ConnectionID {
			t.Fatalf("wrong owner: %+v", event)
		}
		encoded, _ := json.Marshal(event.Payload)
		if (event.UserOpenID == "page-a" && strings.Contains(string(encoded), "private-b")) ||
			(event.UserOpenID == "page-b" && strings.Contains(string(encoded), "private-a")) {
			t.Fatal("cross-tenant payload leakage")
		}
	}
	// Same events arrive in separate batches, reversed and with reordered keys.
	for _, retry := range []string{
		`{"entry":[{"changes":[{"value":{"message":"private-b"},"field":"feed"}],"time":1,"id":"page-b"}],"object":"page"}`,
		`{"object":"page","entry":[{"id":"page-a","time":1,"changes":[{"field":"live_videos","value":{"id":"live-a"}},{"field":"feed","value":{"message":"private-a"}}]}]}`,
	} {
		if err := receiveFacebookTestBody(uc, retry); err != nil {
			t.Fatal(err)
		}
	}
	if len(repo.events) != 3 {
		t.Fatal("rebatching created duplicate receipts")
	}
}

func TestFacebookWebhookRetriesAfterPartialPersistence(t *testing.T) {
	repo := &facebookFailingClaimRepo{fakePlatformRepo: &fakePlatformRepo{}, failPage: "page-b"}
	uc := newTestPlatformWebhookUsecase(repo, config.PlatformWebhookConfig{FacebookAppSecret: "secret"})
	body := `{"object":"page","entry":[{"id":"page-a","changes":[{"field":"feed","value":{}}]},{"id":"page-b","changes":[{"field":"feed","value":{}}]}]}`
	if err := receiveFacebookTestBody(uc, body); err == nil {
		t.Fatal("database failure was acknowledged")
	}
	if len(repo.events) != 1 {
		t.Fatalf("expected only first durable receipt, got %d", len(repo.events))
	}
	if err := receiveFacebookTestBody(uc, body); err != nil {
		t.Fatal(err)
	}
	if len(repo.events) != 2 {
		t.Fatalf("expected two receipts after retry, got %d", len(repo.events))
	}
	if state := repo.webhookStates[repo.eventKey(repo.events[0])]; state.attempt != 1 {
		t.Fatal("already processed event was applied again")
	}
}

func TestFacebookWebhookValidationAndOwnershipFailClosed(t *testing.T) {
	repo := &fakePlatformRepo{tokensByOpenID: map[string]*domain.StoredConnectionTokens{
		"same-id": {TenantID: "page-tenant", ConnectionID: "page-connection"},
	}}
	uc := newTestPlatformWebhookUsecase(repo, config.PlatformWebhookConfig{FacebookAppSecret: "secret"})
	invalid := `{"object":"page","entry":[{"id":"same-id","changes":[{"field":"feed","value":{}}]},{"id":"","changes":[]}]}`
	if err := receiveFacebookTestBody(uc, invalid); !errors.Is(err, domain.ErrValidation) || len(repo.events) != 0 {
		t.Fatalf("invalid batch partially persisted: %v, %d", err, len(repo.events))
	}
	if err := receiveFacebookTestBody(uc, `{"object":"user","entry":[{"id":"same-id","changes":[{"field":"feed","value":{}}]}]}`); err != nil {
		t.Fatal(err)
	}
	if len(repo.events) != 1 || repo.events[0].TenantID != "" || repo.events[0].PlatformConnectionID != "" {
		t.Fatal("non-Page object inherited Page ownership")
	}
	unsigned := []byte(`{"object":"page","entry":[{"id":"same-id","changes":[]}]}`)
	if err := uc.ReceiveWebhook(context.Background(), domain.PlatformFacebook, nil, unsigned); !errors.Is(err, domain.ErrWebhookSignatureInvalid) || len(repo.events) != 1 {
		t.Fatal("unsigned payload was accepted")
	}
}

func receiveFacebookTestBody(uc domain.PlatformWebhookUsecase, body string) error {
	raw := []byte(body)
	return uc.ReceiveWebhook(context.Background(), domain.PlatformFacebook,
		map[string][]string{"X-Hub-Signature-256": {facebookSignature("secret", raw)}}, raw)
}

type facebookFailingClaimRepo struct {
	*fakePlatformRepo
	failPage string
}

func (r *facebookFailingClaimRepo) ClaimWebhookEvent(ctx context.Context, event domain.WebhookEventRecord, now, leaseUntil time.Time) (*domain.WebhookEventClaim, error) {
	if event.UserOpenID == r.failPage {
		r.failPage = ""
		return nil, errors.New("temporary database failure")
	}
	return r.fakePlatformRepo.ClaimWebhookEvent(ctx, event, now, leaseUntil)
}
