package repository

import (
	"errors"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
	"testing"
	"time"
)

func TestPostgresTikTokPublicationWebhooksVisibilityAndPollingRace(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	p := publicationFixture(tenant, connection)
	if _, err := repo.ReserveTikTokPublication(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishTikTokPublication(t.Context(), tenant, connection, p.RequestID, "receipt", "", "PROCESSING_DOWNLOAD"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Minute).Truncate(time.Second)
	pollStarted := time.Now().Add(-time.Second)
	apply := func(kind, id string, at time.Time) {
		t.Helper()
		if err := repo.ApplyTikTokPublicationWebhook(t.Context(), domain.TikTokPublicationWebhook{Event: kind, ExternalAccountID: tenant, PublishID: "receipt", PostID: id, CreatedAt: at, Reason: "failed"}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() *domain.TikTokPublication {
		t.Helper()
		v, err := repo.GetTikTokPublicationByPublishID(t.Context(), tenant, connection, "receipt")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	apply(tiktok.EventPostPublishPubliclyAvailable, "7548876543210987654", now)
	apply(tiktok.EventPostPublishPubliclyAvailable, "7548876543210987655", now)
	apply(tiktok.EventPostPublishNoLongerPubliclyAvailable, "7548876543210987654", now.Add(2*time.Second))
	apply(tiktok.EventPostPublishPubliclyAvailable, "7548876543210987654", now.Add(time.Second))
	apply(tiktok.EventPostPublishPubliclyAvailable, "7548876543210987654", now.Add(2*time.Second))
	apply(tiktok.EventPostPublishFailed, "", now.Add(-time.Second))
	apply(tiktok.EventPostPublishInboxDelivered, "", now.Add(-2*time.Second))
	saved := read()
	if saved.Status != "PUBLISH_COMPLETE" || saved.FailReason != "" || len(saved.PostIDs) != 1 || saved.PostIDs[0] != "7548876543210987655" {
		t.Fatalf("stale events changed publication: %+v", saved)
	}
	if err := repo.UpdateTikTokPublicationStatus(t.Context(), tenant, connection, "receipt", domain.TikTokPostStatusResponse{Status: "PUBLISH_COMPLETE", PubliclyAvailablePostID: []string{"7548876543210987654"}}, pollStarted); err != nil {
		t.Fatal(err)
	}
	if saved = read(); len(saved.PostIDs) != 1 || saved.PostIDs[0] != "7548876543210987655" {
		t.Fatalf("in-flight poll overwrote webhook: %+v", saved)
	}
	apply(tiktok.EventPostPublishPubliclyAvailable, "7548876543210987654", now.Add(3*time.Second))
	apply(tiktok.EventPostPublishPubliclyAvailable, "7548876543210987654", now.Add(3*time.Second))
	if len(read().PostIDs) != 2 {
		t.Fatal("new public event not restored exactly once")
	}
}

func TestPostgresTikTokPublicationWebhookIdentityAndEarlyReceipt(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	p := publicationFixture(tenant, connection)
	if _, err := repo.ReserveTikTokPublication(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	event := domain.TikTokPublicationWebhook{Event: tiktok.EventPostPublishComplete, ExternalAccountID: tenant, PublishID: "receipt", CreatedAt: time.Now()}
	if err := repo.ApplyTikTokPublicationWebhook(t.Context(), event); !errors.Is(err, domain.ErrPublicationNotFound) {
		t.Fatalf("early webhook must remain retryable: %v", err)
	}
	if err := repo.FinishTikTokPublication(t.Context(), tenant, connection, p.RequestID, "receipt", "", "PROCESSING_DOWNLOAD"); err != nil {
		t.Fatal(err)
	}
	otherTenant, _ := refreshTestConnection(t, repo)
	event.ExternalAccountID = otherTenant
	if _, err := repo.GetTikTokPublicationByAccountPublishID(t.Context(), otherTenant, "receipt"); !errors.Is(err, domain.ErrPublicationNotFound) {
		t.Fatal("receipt exposed to other account")
	}
	if err := repo.ApplyTikTokPublicationWebhook(t.Context(), event); !errors.Is(err, domain.ErrPublicationNotFound) {
		t.Fatal("foreign account modified publication")
	}
	event.ExternalAccountID = tenant
	if err := repo.ApplyTikTokPublicationWebhook(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	owner, err := repo.GetTikTokPublicationByAccountPublishID(t.Context(), tenant, "receipt")
	if err != nil || owner.TenantID != tenant || owner.ConnectionID != connection || owner.Status != "PUBLISH_COMPLETE" {
		t.Fatalf("incorrect receipt owner or state: %+v %v", owner, err)
	}
}
