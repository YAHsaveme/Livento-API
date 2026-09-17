package usecase

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

type reconciliationTestRepo struct {
	fakePlatformRepo
	claimCount, finishCount int
	delay                   time.Duration
	claimErr                error
}

func (r *reconciliationTestRepo) ClaimTikTokPublicationCheck(context.Context) (*domain.TikTokPublicationCheck, error) {
	r.claimCount++
	if r.claimErr != nil {
		return nil, r.claimErr
	}
	if r.claimCount > 1 {
		return nil, nil
	}
	return &domain.TikTokPublicationCheck{ID: "id", TenantID: "tenant", ConnectionID: "connection", PublishID: "receipt", Attempt: 4}, nil
}
func (r *reconciliationTestRepo) FinishTikTokPublicationCheck(_ context.Context, p domain.TikTokPublicationCheck, d time.Duration) error {
	r.finishCount++
	r.delay = d
	return nil
}

type reconciliationReader struct {
	calls int
	err   error
}

func (r *reconciliationReader) FetchPostStatus(ctx context.Context, tenant, connection string, req domain.TikTokPostStatusRequest) (*domain.TikTokPostStatusResponse, error) {
	r.calls++
	if tenant != "tenant" || connection != "connection" || req.PublishID != "receipt" {
		return nil, errors.New("wrong binding")
	}
	return &domain.TikTokPostStatusResponse{Status: "PROCESSING_DOWNLOAD"}, r.err
}
func TestTikTokReconciliationSchedulesReadOnlyRecovery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		delay time.Duration
	}{
		{"processing", nil, 4 * time.Minute}, {"provider unavailable", errors.New("provider secret must not be logged"), 4 * time.Minute}, {"quota", domain.ErrTikTokDisplayRateLimited, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &reconciliationTestRepo{}
			reader := &reconciliationReader{err: tc.err}
			worker := NewTikTokPublicationReconciler(repo, reader, nil)
			if err := worker.sweep(t.Context()); err != nil {
				t.Fatal(err)
			}
			if reader.calls != 1 || repo.finishCount != 1 || repo.delay != tc.delay {
				t.Fatalf("calls=%d finish=%d delay=%v", reader.calls, repo.finishCount, repo.delay)
			}
		})
	}
	for _, attempt := range []int{8, 20, 1000000} {
		if reconciliationDelay(attempt) != time.Hour {
			t.Fatal("backoff overflow")
		}
	}
	repo := &reconciliationTestRepo{claimErr: errors.New("database unavailable")}
	reader := &reconciliationReader{}
	if err := NewTikTokPublicationReconciler(repo, reader, nil).sweep(t.Context()); err == nil || reader.calls != 0 {
		t.Fatal("queried provider without claim")
	}
}

type statusReadTestRepo struct {
	fakePlatformRepo
	allowed  bool
	limitErr error
	saved    *domain.TikTokPublication
	account  string
}

func (r *statusReadTestRepo) AcquireTikTokStatusRead(_ context.Context, account string) (bool, error) {
	r.account = account
	return r.allowed, r.limitErr
}
func (r *statusReadTestRepo) GetTikTokPublicationByPublishID(context.Context, string, string, string) (*domain.TikTokPublication, error) {
	if r.saved != nil {
		return r.saved, nil
	}
	return nil, domain.ErrPublicationNotFound
}
func TestTikTokStatusFetchUsesSharedQuotaAndIdentity(t *testing.T) {
	for _, tc := range []struct {
		name            string
		allowed         bool
		dbErr           bool
		changedIdentity bool
		wantCalls       int
	}{
		{name: "quota blocked"}, {name: "database failure", dbErr: true}, {name: "legacy receipt", allowed: true, wantCalls: 1}, {name: "identity replaced", allowed: true, changedIdentity: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/v2/post/publish/status/fetch/" {
					t.Error("unexpected mutation endpoint")
				}
				_, _ = w.Write([]byte(`{"data":{"status":"PROCESSING_DOWNLOAD"},"error":{"code":"ok"}}`))
			}))
			defer server.Close()
			repo := &statusReadTestRepo{allowed: tc.allowed}
			repo.tokens = &domain.StoredConnectionTokens{TenantID: "tenant", ConnectionID: "connection", ExternalAccountID: "account", Platform: domain.PlatformTikTok, Status: domain.ConnectionStatusActive, AccessToken: "access", AccessExpiresAt: time.Now().Add(time.Hour)}
			if tc.dbErr {
				repo.limitErr = errors.New("db")
			}
			if tc.changedIdentity {
				repo.saved = &domain.TikTokPublication{ExternalAccountID: "old-account"}
			}
			client := tiktok.NewClient("key", "secret")
			client.BaseURL = server.URL
			client.HTTPClient = server.Client()
			_, err := NewTikTokUsecase(repo, client, nil, nil).FetchPostStatus(t.Context(), "tenant", "connection", domain.TikTokPostStatusRequest{PublishID: "receipt"})
			if calls != tc.wantCalls || (err != nil) != (tc.wantCalls == 0) {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			if !tc.changedIdentity && repo.account != "account" {
				t.Fatal("limit not keyed by authenticated account")
			}
		})
	}
}
