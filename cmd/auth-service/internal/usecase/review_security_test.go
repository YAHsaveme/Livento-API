package usecase

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

type googleTransport struct{}

func (googleTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"access_token":"fixture","token_type":"Bearer"}`
	if strings.Contains(r.URL.Host, "googleapis") {
		body = `{"id":"google-victim","email":"victim@example.test","verified_email":true,"name":"Victim"}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestGoogleCannotActivatePreregisteredPassword(t *testing.T) {
	repo := newFakeAuthRepo()
	uc := newSyncUsecase(repo, &fakeMailer{})
	registerAndLogin(t, uc, "victim@example.test")
	uc.oauthCfg = &oauth2.Config{ClientID: "fixture", Endpoint: oauth2.Endpoint{TokenURL: "https://oauth.invalid/token"}}
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: googleTransport{}})
	pair, err := uc.GoogleLogin(ctx, "code")
	if err == nil || pair != nil {
		t.Fatal("Google activated a password chosen by an unverified registrant")
	}
	if repo.usersByEmail["victim@example.test"].EmailVerifiedAt != nil {
		t.Fatal("unverified account was modified")
	}
}

type reviewSecurity struct{ beforeAccept func() }

func (*reviewSecurity) IssueVerification(context.Context, string, string, string) (bool, error) {
	return true, nil
}
func (*reviewSecurity) ConsumeVerification(context.Context, string, string, string) (bool, error) {
	return true, nil
}
func (s *reviewSecurity) AcceptLegal(context.Context, string, string) error {
	if s.beforeAccept != nil {
		s.beforeAccept()
	}
	return nil
}
func (*reviewSecurity) VerifyGoogleEmail(context.Context, string, string) error { return nil }

func TestResetRevokesAccessIssuancePaths(t *testing.T) {
	for _, path := range []string{"consent", "verification", "me", "consent race"} {
		t.Run(path, func(t *testing.T) {
			repo := newFakeAuthRepo()
			uc := newSyncUsecase(repo, &fakeMailer{})
			pair := registerAndLogin(t, uc, "victim@example.test")
			user := repo.usersByEmail["victim@example.test"]
			sec := &reviewSecurity{}
			uc.security = sec
			revoke := func() { repo.validAfter[user.ID] = time.Now().Add(time.Millisecond) }
			if path == "consent race" {
				sec.beforeAccept = revoke
			} else {
				revoke()
			}
			var err error
			switch path {
			case "consent", "consent race":
				_, err = uc.AcceptLegal(t.Context(), pair.AccessToken, CurrentLegalVersion)
			case "verification":
				_, err = uc.VerifyEmail(t.Context(), pair.AccessToken, "123456")
			case "me":
				_, err = uc.GetMe(t.Context(), pair.AccessToken)
			}
			if !errors.Is(err, ErrTokenRevoked) {
				t.Fatalf("stale access accepted: %v", err)
			}
			active := 0
			for _, record := range repo.refreshTokens {
				if !record.revoked {
					active++
				}
			}
			if active > 1 {
				t.Fatal("replacement refresh remains usable")
			}
		})
	}
}
