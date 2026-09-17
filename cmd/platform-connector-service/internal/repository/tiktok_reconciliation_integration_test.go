package repository

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/tiktok"
)

func pendingPublication(t *testing.T, r *postgresPlatformRepo) *domain.TikTokPublication {
	t.Helper()
	tenant, connection := refreshTestConnection(t, r)
	p := publicationFixture(tenant, connection)
	if _, err := r.ReserveTikTokPublication(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if err := r.FinishTikTokPublication(t.Context(), tenant, connection, p.RequestID, "receipt-"+p.ID, "", "PROCESSING_DOWNLOAD"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(t.Context(), "UPDATE tiktok_publications SET status_check_after=CURRENT_TIMESTAMP-INTERVAL '1 second' WHERE id=$1", p.ID); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestPostgresTikTokReconciliationLeaseAndFencing(t *testing.T) {
	r := isolatedTikTokRepository(t)
	p := pendingPublication(t, r)
	winners := make(chan *domain.TikTokPublicationCheck, 12)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			item, err := r.ClaimTikTokPublicationCheck(t.Context())
			if err != nil {
				t.Error(err)
			}
			winners <- item
		}()
	}
	wg.Wait()
	close(winners)
	var claim *domain.TikTokPublicationCheck
	count := 0
	for c := range winners {
		if c != nil {
			claim = c
			count++
		}
	}
	if count != 1 || claim.Attempt != 1 || claim.TenantID != p.TenantID || claim.ConnectionID != p.ConnectionID {
		t.Fatalf("invalid exclusive claim: %d %+v", count, claim)
	}
	if _, err := r.db.Exec(t.Context(), "UPDATE tiktok_publications SET status_check_after=CURRENT_TIMESTAMP-INTERVAL '1 second' WHERE id=$1", p.ID); err != nil {
		t.Fatal(err)
	}
	next, err := r.ClaimTikTokPublicationCheck(t.Context())
	if err != nil || next == nil || next.Attempt != 2 {
		t.Fatalf("lease recovery: %+v %v", next, err)
	}
	if err := r.FinishTikTokPublicationCheck(t.Context(), *claim, time.Hour); err != nil {
		t.Fatal(err)
	}
	var distant bool
	if err := r.db.QueryRow(t.Context(), "SELECT status_check_after>CURRENT_TIMESTAMP+INTERVAL '10 minutes' FROM tiktok_publications WHERE id=$1", p.ID).Scan(&distant); err != nil || distant {
		t.Fatalf("stale claim moved schedule: %v", err)
	}
	if err := r.FinishTikTokPublicationCheck(t.Context(), *next, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := r.db.QueryRow(t.Context(), "SELECT status_check_after>CURRENT_TIMESTAMP+INTERVAL '50 minutes' FROM tiktok_publications WHERE id=$1", p.ID).Scan(&distant); err != nil || !distant {
		t.Fatalf("current claim did not schedule: %v", err)
	}
}
func TestPostgresTikTokStatusReadSharedQuota(t *testing.T) {
	r := isolatedTikTokRepository(t)
	var count atomic.Int32
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := r.AcquireTikTokStatusRead(t.Context(), "shared-account")
			if err != nil {
				t.Error(err)
			}
			if ok {
				count.Add(1)
			}
		}()
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatalf("quota winners=%d", count.Load())
	}
	if ok, err := r.AcquireTikTokStatusRead(t.Context(), "different-account"); err != nil || !ok {
		t.Fatalf("independent account blocked: %v", err)
	}
	if _, err := r.db.Exec(t.Context(), "UPDATE tiktok_status_read_limits SET next_allowed_at=CURRENT_TIMESTAMP-INTERVAL '1 second' WHERE external_account_id='shared-account'"); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.AcquireTikTokStatusRead(t.Context(), "shared-account"); err != nil || !ok {
		t.Fatalf("quota not renewed: %v", err)
	}
}
func TestPostgresTikTokReconciliationEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, sql     string
		want, expired bool
	}{
		{"processing", "SELECT 1", true, false},
		{"failed", "UPDATE tiktok_publications SET status='FAILED'", false, false},
		{"private complete", "UPDATE tiktok_publications SET status='PUBLISH_COMPLETE'", false, false},
		{"awaiting moderation", "UPDATE tiktok_publications SET status='PUBLISH_COMPLETE',privacy_level='PUBLIC_TO_EVERYONE'", true, false},
		{"public complete", "UPDATE tiktok_publications SET status='PUBLISH_COMPLETE',privacy_level='PUBLIC_TO_EVERYONE',post_ids=ARRAY['7548876543210987654']", false, false},
		{"missing receipt", "UPDATE tiktok_publications SET publish_id=NULL,status='OUTCOME_UNKNOWN'", false, false},
		{"expired", "UPDATE tiktok_publications SET created_at=CURRENT_TIMESTAMP-INTERVAL '73 hours'", false, true},
		{"revoked", "UPDATE platform_connections SET status='disconnected'", false, false},
		{"different identity", "UPDATE platform_connections SET external_account_id='replacement-account'", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := isolatedTikTokRepository(t)
			p := pendingPublication(t, r)
			if _, err := r.db.Exec(t.Context(), tc.sql); err != nil {
				t.Fatal(err)
			}
			item, err := r.ClaimTikTokPublicationCheck(t.Context())
			if err != nil || (item != nil) != tc.want {
				t.Fatalf("claim=%+v error=%v", item, err)
			}
			page, err := r.ListTikTokPublications(t.Context(), p.TenantID, p.ConnectionID, "")
			if err != nil || len(page.Items) != 1 || page.Items[0].AutomaticCheckExpired != tc.expired {
				t.Fatalf("history expiry=%+v error=%v", page, err)
			}
		})
	}
}

// Runs the actual worker -> usecase -> SDK -> database path without a browser or webhook.
func TestPostgresTikTokReconciliationCompletesWithoutWebhook(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	p := pendingPublication(t, repo)
	if _, err := repo.db.Exec(t.Context(), "UPDATE platform_connections SET token_expires_at=CURRENT_TIMESTAMP+INTERVAL '1 hour' WHERE id=$1", p.ConnectionID); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v2/post/publish/status/fetch/" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer old-access" {
			t.Error("unexpected provider request")
			w.WriteHeader(400)
			return
		}
		var body struct {
			PublishID string `json:"publish_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.PublishID != "receipt-"+p.ID {
			t.Error("wrong receipt")
			w.WriteHeader(400)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"status":"PUBLISH_COMPLETE","publicaly_available_post_id":[7548876543210987654]},"error":{"code":"ok"}}`))
	}))
	defer server.Close()
	client := tiktok.NewClient("key", "secret")
	client.BaseURL = server.URL
	client.HTTPClient = server.Client()
	worker := usecase.NewTikTokPublicationReconciler(repo, usecase.NewTikTokUsecase(repo, client, nil, nil), nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Error("worker did not stop")
		}
	}()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("worker did not reconcile the publication")
		case <-ticker.C:
			page, err := repo.ListTikTokPublications(ctx, p.TenantID, p.ConnectionID, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Items) == 1 && page.Items[0].Status == "PUBLISH_COMPLETE" {
				item := page.Items[0]
				if item.LastStatusCheckedAt == nil || item.AutomaticCheckExpired || len(item.PostIDs) != 1 || item.PostIDs[0] != "7548876543210987654" || calls.Load() != 1 {
					t.Fatalf("incomplete ledger: %+v calls=%d", item, calls.Load())
				}
				return
			}
		}
	}
}
