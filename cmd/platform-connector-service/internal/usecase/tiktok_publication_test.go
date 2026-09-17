package usecase

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

type publicationTestRepo struct {
	fakePlatformRepo
	mu       sync.Mutex
	saved    *domain.TikTokPublication
	failSave bool
	failRead bool
}

func (r *publicationTestRepo) GetTikTokPublicationRequest(context.Context, string, string, string) (*domain.TikTokPublication, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failRead {
		return nil, errors.New("database unavailable")
	}
	if r.saved == nil {
		return nil, domain.ErrPublicationNotFound
	}
	copy := *r.saved
	return &copy, nil
}
func (r *publicationTestRepo) ReserveTikTokPublication(_ context.Context, p *domain.TikTokPublication) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved != nil {
		return false, nil
	}
	copy := *p
	copy.Status = "SUBMITTING"
	r.saved = &copy
	return true, nil
}
func (r *publicationTestRepo) FinishTikTokPublication(_ context.Context, _, _, _, publish, upload, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failSave {
		return errors.New("commit failed")
	}
	r.saved.PublishID, r.saved.UploadURL, r.saved.Status = publish, upload, status
	return nil
}

func TestTikTokPublicationConcurrentIdempotencyAndUnknownOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		providerFail, storageFail, readFail bool
	}{
		{name: "success"}, {name: "provider connection lost", providerFail: true}, {name: "receipt storage failed", storageFail: true}, {name: "ledger unavailable", readFail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			var initCalls atomic.Int32
			repo := &publicationTestRepo{failSave: tc.storageFail, failRead: tc.readFail, fakePlatformRepo: fakePlatformRepo{tokens: &domain.StoredConnectionTokens{ConnectionID: "connection", TenantID: "tenant", ExternalAccountID: "open", Platform: domain.PlatformTikTok, Status: domain.ConnectionStatusActive, AccessToken: "access", AccessExpiresAt: now.Add(time.Hour)}}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/v2/post/publish/creator_info/query/" {
					_, _ = w.Write([]byte(`{"data":{"privacy_level_options":["SELF_ONLY"]},"error":{"code":"ok"}}`))
					return
				}
				initCalls.Add(1)
				repo.mu.Lock()
				reserved := repo.saved != nil
				repo.mu.Unlock()
				if !reserved {
					t.Error("provider invoked before durable reservation")
				}
				if tc.providerFail {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				_, _ = w.Write([]byte(`{"data":{"publish_id":"receipt"},"error":{"code":"ok"}}`))
			}))
			defer server.Close()
			client := tiktok.NewClient("key", "secret")
			client.BaseURL = server.URL
			client.HTTPClient = server.Client()
			uc := NewTikTokUsecaseWithOptions(repo, client, nil, catalogClock{now: now}, TikTokOptions{CredentialEncryptionConfigured: true})
			req := domain.TikTokDirectVideoPostRequest{RequestID: uuid.NewString(), PostInfo: domain.TikTokPostInfo{PrivacyLevel: "SELF_ONLY", Title: "caption"}, SourceInfo: domain.TikTokVideoSourceInfo{Source: "PULL_FROM_URL", VideoURL: "https://media.example/video.mp4?private-signature=not-stored"}}
			results := make(chan error, 8)
			for range 8 {
				go func() { _, err := uc.InitDirectVideoPost(t.Context(), "tenant", "connection", req); results <- err }()
			}
			for range 8 {
				err := <-results
				if err != nil && !errors.Is(err, domain.ErrPublicationOutcomeUnknown) && !tc.readFail {
					t.Error(err)
				}
			}
			want := int32(1)
			if tc.readFail {
				want = 0
			}
			if initCalls.Load() != want {
				t.Fatalf("init calls=%d want=%d", initCalls.Load(), want)
			}
			result, err := uc.InitDirectVideoPost(t.Context(), "tenant", "connection", req)
			if !tc.providerFail && !tc.storageFail && !tc.readFail {
				if err != nil || result.PublishID != "receipt" {
					t.Fatalf("replay=%+v %v", result, err)
				}
				req.PostInfo.Title = "changed caption"
				if _, err := uc.InitDirectVideoPost(t.Context(), "tenant", "connection", req); !errors.Is(err, domain.ErrPublicationConflict) {
					t.Fatalf("key reused for changed content: %v", err)
				}
			} else if err == nil {
				t.Fatal("unknown or unavailable state accepted as success")
			}
			if initCalls.Load() != want {
				t.Fatal("replay resent provider mutation")
			}
		})
	}
}
