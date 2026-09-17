package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTikTokRejectsOtherPlatformBeforeSendingItsCredentials(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(500) }))
	defer server.Close()
	client := tiktok.NewClient("key", "secret")
	client.BaseURL = server.URL
	client.HTTPClient = server.Client()
	repo := &fakePlatformRepo{
		connection: &domain.PlatformConnection{ID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformYouTube},
		tokens:     &domain.StoredConnectionTokens{ConnectionID: "connection-1", TenantID: "tenant-1", Platform: domain.PlatformYouTube, AccessToken: "youtube-token", AccessExpiresAt: time.Now().Add(time.Hour)},
	}
	service := NewTikTokUsecase(repo, client, nil, nil)
	operations := []struct {
		name string
		call func() error
	}{
		{"profile", func() error {
			_, err := service.GetConnectionProfile(context.Background(), "tenant-1", "connection-1")
			return err
		}},
		{"creator", func() error {
			_, err := service.QueryCreatorInfo(context.Background(), "tenant-1", "connection-1")
			return err
		}},
		{"post", func() error {
			_, err := service.InitDirectVideoPost(context.Background(), "tenant-1", "connection-1", domain.TikTokDirectVideoPostRequest{})
			return err
		}},
		{"status", func() error {
			_, err := service.FetchPostStatus(context.Background(), "tenant-1", "connection-1", domain.TikTokPostStatusRequest{PublishID: "id"})
			return err
		}},
		{"refresh", func() error {
			_, err := service.RefreshConnection(context.Background(), "tenant-1", "connection-1")
			return err
		}},
		{"revoke", func() error { return service.RevokeConnection(context.Background(), "tenant-1", "connection-1") }},
		{"get", func() error {
			_, err := service.GetConnection(context.Background(), "tenant-1", "connection-1")
			return err
		}},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			if err := operation.call(); !errors.Is(err, domain.ErrConnectionNotFound) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if calls != 0 || repo.disconnected {
		t.Fatalf("unexpected provider calls=%d disconnected=%v", calls, repo.disconnected)
	}
}

type tiktokOrderRepo struct {
	fakePlatformRepo
	order *domain.TradeOrder
}

func (r *tiktokOrderRepo) GetTradeOrderByInternalID(context.Context, string, string) (*domain.TradeOrder, error) {
	return r.order, nil
}
func TestTikTokOrderStatusRequiresKnownTenant(t *testing.T) {
	for _, owner := range []string{"", "other-tenant", "tenant-1"} {
		t.Run("owner-"+owner, func(t *testing.T) {
			repo := &tiktokOrderRepo{order: &domain.TradeOrder{TenantID: owner, InternalOrderID: "order-1", Status: domain.OrderStatusSuccess}}
			status, err := NewTikTokUsecase(repo, nil, nil, nil).GetOrderStatus(context.Background(), "tenant-1", "order-1")
			if owner == "tenant-1" {
				if err != nil || !status.IsFulfilled {
					t.Fatalf("status=%+v err=%v", status, err)
				}
				return
			}
			if status != nil || !errors.Is(err, domain.ErrOrderNotFound) {
				t.Fatalf("unowned or foreign order exposed: %+v %v", status, err)
			}
		})
	}
}

func TestTikTokPublicPostIDSurvivesJavaScriptBoundary(t *testing.T) {
	response := domain.TikTokPostStatusResponse{Status: "PUBLISH_COMPLETE", PubliclyAvailablePostID: tiktokPostIDs([]int64{7548876543210987654})}
	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"7548876543210987654"`) {
		t.Fatalf("post ID must be a JSON string: %s", raw)
	}
}

func TestTikTokPostInfoRespectsCurrentCreatorPermissions(t *testing.T) {
	yes, no := true, false
	creator := &tiktok.CreatorInfo{PrivacyLevelOptions: []string{tiktok.PrivacySelfOnly}, CommentDisabled: true, DuetDisabled: true, StitchDisabled: true}
	for _, testcase := range []struct {
		name  string
		info  domain.TikTokPostInfo
		valid bool
	}{
		{"no default privacy", domain.TikTokPostInfo{}, false},
		{"changed privacy permission", domain.TikTokPostInfo{PrivacyLevel: tiktok.PrivacyPublicToEveryone}, false},
		{"branded private", domain.TikTokPostInfo{PrivacyLevel: tiktok.PrivacySelfOnly, BrandContentToggle: &yes}, false},
		{"blocked comments", domain.TikTokPostInfo{PrivacyLevel: tiktok.PrivacySelfOnly, DisableComment: &no}, false},
		{"blocked duet", domain.TikTokPostInfo{PrivacyLevel: tiktok.PrivacySelfOnly, DisableDuet: &no}, false},
		{"blocked stitch", domain.TikTokPostInfo{PrivacyLevel: tiktok.PrivacySelfOnly, DisableStitch: &no}, false},
		{"UTF16 title limit", domain.TikTokPostInfo{PrivacyLevel: tiktok.PrivacySelfOnly, Title: strings.Repeat(string(rune(0x10400)), 1101)}, false},
		{"safe omitted interactions", domain.TikTokPostInfo{PrivacyLevel: tiktok.PrivacySelfOnly}, true},
	} {
		t.Run(testcase.name, func(t *testing.T) {
			err := validateTikTokPostInfo(testcase.info, creator)
			if testcase.valid && err != nil {
				t.Fatal(err)
			}
			if !testcase.valid && !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("expected validation error, got %v", err)
			}
		})
	}
}
