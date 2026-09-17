package repository

import (
	"bytes"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func publicationFixture(tenant, connection string) *domain.TikTokPublication {
	return &domain.TikTokPublication{ID: uuid.NewString(), RequestID: uuid.NewString(), TenantID: tenant, ConnectionID: connection, ExternalAccountID: tenant, ActorID: "actor", RequestHash: make([]byte, 32), Caption: "video", PrivacyLevel: "SELF_ONLY", Source: "PULL_FROM_URL"}
}

func TestPostgresTikTokPublicationReservationAndTenantIsolation(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	p := publicationFixture(tenant, connection)
	var winners atomic.Int32
	var wg sync.WaitGroup
	failures := make(chan error, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			created, err := repo.ReserveTikTokPublication(t.Context(), p)
			if created {
				winners.Add(1)
			}
			failures <- err
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	if winners.Load() != 1 {
		t.Fatalf("reservation winners=%d", winners.Load())
	}
	upload := "https://upload.example/secret-capability"
	if err := repo.FinishTikTokPublication(t.Context(), tenant, connection, p.RequestID, "receipt", upload, "PROCESSING_UPLOAD"); err != nil {
		t.Fatal(err)
	}
	restored, err := repo.GetTikTokPublicationRequest(t.Context(), tenant, connection, p.RequestID)
	if err != nil || restored.UploadURL != upload {
		t.Fatalf("encrypted receipt replay failed: %v", err)
	}
	if _, err := repo.GetTikTokPublicationRequest(t.Context(), uuid.NewString(), connection, p.RequestID); !errors.Is(err, domain.ErrPublicationNotFound) {
		t.Fatalf("cross-tenant receipt exposed: %v", err)
	}
	page, err := repo.ListTikTokPublications(t.Context(), tenant, connection, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(page)
	if bytes.Contains(raw, []byte("secret-capability")) || bytes.Contains(raw, []byte("request_hash")) || bytes.Contains(raw, []byte("actor")) {
		t.Fatal("history exposed private ledger fields")
	}
	var ciphertext []byte
	if err := repo.db.QueryRow(t.Context(), "SELECT upload_url_ciphertext FROM tiktok_publications WHERE id=$1", p.ID).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if len(ciphertext) == 0 || bytes.Contains(ciphertext, []byte(upload)) {
		t.Fatal("upload capability not encrypted")
	}
	foreign, err := repo.ListTikTokPublications(t.Context(), uuid.NewString(), connection, "")
	if err != nil || len(foreign.Items) != 0 {
		t.Fatalf("foreign history exposed: %v", err)
	}
}

func TestPostgresTikTokPublicationProgressDoesNotRegress(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	p := publicationFixture(tenant, connection)
	if _, err := repo.ReserveTikTokPublication(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishTikTokPublication(t.Context(), tenant, connection, p.RequestID, "receipt", "", "PROCESSING_DOWNLOAD"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	complete := domain.TikTokPostStatusResponse{Status: "PUBLISH_COMPLETE", PubliclyAvailablePostID: []string{"7548876543210987654"}, DownloadedBytes: 200}
	if err := repo.UpdateTikTokPublicationStatus(t.Context(), tenant, connection, "receipt", complete, now); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{now.Add(-time.Second), now.Add(time.Second)} {
		if err := repo.UpdateTikTokPublicationStatus(t.Context(), tenant, connection, "receipt", domain.TikTokPostStatusResponse{Status: "PROCESSING_DOWNLOAD", DownloadedBytes: 5}, at); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := repo.GetTikTokPublicationByPublishID(t.Context(), tenant, connection, "receipt")
	if err != nil || saved.Status != "PUBLISH_COMPLETE" || saved.DownloadedBytes != 200 || len(saved.PostIDs) != 1 {
		t.Fatalf("progress regressed: %+v %v", saved, err)
	}
}

func TestPostgresTikTokPublicationHistoryPaginationAndAbandonedSend(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	for range 52 {
		p := publicationFixture(tenant, connection)
		if _, err := repo.ReserveTikTokPublication(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.db.Exec(t.Context(), "UPDATE tiktok_publications SET created_at=created_at-INTERVAL '3 minutes'"); err != nil {
		t.Fatal(err)
	}
	first, err := repo.ListTikTokPublications(t.Context(), tenant, connection, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 50 || first.NextCursor == "" || first.Items[0].Status != "OUTCOME_UNKNOWN" {
		t.Fatalf("first page=%+v", first)
	}
	last, err := repo.ListTikTokPublications(t.Context(), tenant, connection, first.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(last.Items) != 2 || last.NextCursor != "" {
		t.Fatalf("last page=%+v", last)
	}
	for _, a := range first.Items {
		for _, b := range last.Items {
			if a.ID == b.ID {
				t.Fatal("pagination duplicated item")
			}
		}
	}
}
