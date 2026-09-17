package usecase

import (
	"context"
	"errors"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/cmd/platform-connector-service/internal/provideroauth"
	"github.com/livento/livento/pkg/tiktok"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type oauthStateTestRepo struct {
	fakePlatformRepo
	mu          sync.Mutex
	states      map[string]time.Time
	unavailable bool
}

func (r *oauthStateTestRepo) RegisterOAuthState(_ context.Context, p, t, a, s string, expiry time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unavailable {
		return errors.New("database unavailable")
	}
	if r.states == nil {
		r.states = map[string]time.Time{}
	}
	r.states[p+"/"+t+"/"+a+"/"+s] = expiry
	return nil
}
func (r *oauthStateTestRepo) ConsumeOAuthState(_ context.Context, p, t, a, s string, now time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unavailable {
		return errors.New("database unavailable")
	}
	key := p + "/" + t + "/" + a + "/" + s
	expiry, ok := r.states[key]
	if !ok || !expiry.After(now) {
		return domain.ErrOAuthStateUnavailable
	}
	delete(r.states, key)
	return nil
}
func TestTikTokOAuthConsumesBeforeProviderFailureAndBlocksConcurrentReplay(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(http.StatusBadGateway) }))
	defer server.Close()
	client := tiktok.NewClient("key", "secret")
	client.BaseURL = server.URL
	client.HTTPClient = server.Client()
	client.ConfigureOAuth("https://livento.example/tiktok/oauth/callback", nil, "")
	repo := &oauthStateTestRepo{}
	uc := NewTikTokUsecaseWithOptions(repo, client, nil, nil, TikTokOptions{OAuthStateSecret: strings.Repeat("s", 32), CredentialEncryptionConfigured: true})
	first, err := uc.BuildAuthorizationURL(t.Context(), "tenant", "actor", domain.AuthorizationURLRequest{StateNonce: "client-chosen"})
	if err != nil {
		t.Fatal(err)
	}
	next, err := uc.BuildAuthorizationURL(t.Context(), "tenant", "actor", domain.AuthorizationURLRequest{StateNonce: "client-chosen"})
	if err != nil || next.State == first.State {
		t.Fatalf("nonunique server state: %v", err)
	}
	results := make(chan error, 8)
	for range 8 {
		go func() {
			_, err := uc.ExchangeCode(t.Context(), "tenant", "actor", domain.ExchangeCodeRequest{Code: "single-code", State: first.State})
			results <- err
		}()
	}
	rejected := 0
	for range 8 {
		err := <-results
		if err == nil {
			t.Fatal("provider failure accepted")
		}
		if errors.Is(err, domain.ErrOAuthStateUnavailable) {
			rejected++
		}
	}
	if calls.Load() != 1 || rejected != 7 {
		t.Fatalf("calls=%d replay rejections=%d", calls.Load(), rejected)
	}
	repo.unavailable = true
	if result, err := uc.BuildAuthorizationURL(t.Context(), "tenant", "actor", domain.AuthorizationURLRequest{}); err == nil || result != nil {
		t.Fatal("issued without persistence")
	}
	_, err = uc.ExchangeCode(t.Context(), "tenant", "actor", domain.ExchangeCodeRequest{Code: "another-code", State: next.State})
	if err == nil || calls.Load() != 1 {
		t.Fatal("database failure contacted provider")
	}
}

type failingOAuthProvider struct {
	platform string
	calls    atomic.Int32
}

func (p *failingOAuthProvider) Platform() string               { return p.platform }
func (p *failingOAuthProvider) Configured() bool               { return true }
func (p *failingOAuthProvider) MissingConfiguration() []string { return nil }
func (p *failingOAuthProvider) Scopes() []string               { return nil }
func (p *failingOAuthProvider) AuthorizationURL(string, string) (string, error) {
	return "https://provider.example/authorize", nil
}
func (p *failingOAuthProvider) Exchange(context.Context, string, string) ([]provideroauth.Account, error) {
	p.calls.Add(1)
	return nil, provideroauth.ErrProvider
}
func (p *failingOAuthProvider) Refresh(context.Context, provideroauth.TokenSet) (provideroauth.TokenSet, error) {
	return provideroauth.TokenSet{}, provideroauth.ErrProvider
}
func TestPlatformOAuthLedgerAppliesToEveryRegisteredProvider(t *testing.T) {
	for _, platform := range []string{domain.PlatformTikTokShop, domain.PlatformYouTube, domain.PlatformFacebook, domain.PlatformTwitch} {
		t.Run(platform, func(t *testing.T) {
			repo := &oauthStateTestRepo{}
			provider := &failingOAuthProvider{platform: platform}
			uc := NewPlatformOAuthService(repo, []provideroauth.Provider{provider}, PlatformOAuthOptions{StateSecret: strings.Repeat("s", 32), CredentialEncryptionConfigured: true}, nil)
			redirect := "https://livento.example/platform/oauth/callback"
			auth, err := uc.BuildAuthorizationURL(t.Context(), "tenant", "actor", platform, redirect)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := uc.ExchangeCode(t.Context(), "other-tenant", "actor", platform, "code", auth.State, redirect); !errors.Is(err, domain.ErrValidation) {
				t.Fatal(err)
			}
			if provider.calls.Load() != 0 {
				t.Fatal("foreign tenant reached provider")
			}
			if _, err := uc.ExchangeCode(t.Context(), "tenant", "actor", platform, "code", auth.State, redirect); !errors.Is(err, provideroauth.ErrProvider) {
				t.Fatal(err)
			}
			if _, err := uc.ExchangeCode(t.Context(), "tenant", "actor", platform, "code", auth.State, redirect); !errors.Is(err, domain.ErrOAuthStateUnavailable) {
				t.Fatal(err)
			}
			if provider.calls.Load() != 1 {
				t.Fatalf("provider calls=%d", provider.calls.Load())
			}
		})
	}
}
