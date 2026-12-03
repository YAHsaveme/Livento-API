package usecase

import (
	"slices"
	"testing"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

// Pages linked to a Meta business portfolio are missing from /me/accounts
// unless the token carries business_management.
func TestFacebookOAuthRequestsBusinessManagement(t *testing.T) {
	for _, provider := range LoadPlatformOAuthProviders() {
		if provider.Platform() != domain.PlatformFacebook {
			continue
		}
		scopes := provider.Scopes()
		for _, want := range []string{"business_management", "pages_show_list"} {
			if !slices.Contains(scopes, want) {
				t.Fatalf("Facebook scopes %v lack %s", scopes, want)
			}
		}
		return
	}
	t.Fatal("Facebook provider not loaded")
}
