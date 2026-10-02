package repository

import (
	"encoding/base64"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/credential"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

// Invoked by the stream HTTP integration suite to cross Go's internal-package
// boundary using the actual 009 reservation/completion implementation.
func TestFacebook012StreamBindingFixture(t *testing.T) {
	session := os.Getenv("LIVENTO_012_BINDING_SESSION")
	if session == "" {
		t.Skip("only invoked by the 012 stream integration suite")
	}
	raw := os.Getenv("LIVENTO_STREAM_TEST_DATABASE_URL")
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_p0_fb_012_test" {
		t.Fatal("fixture requires the isolated 012 database")
	}
	db, err := pgxpool.New(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	keyring, err := credential.NewKeyring("test", base64.StdEncoding.EncodeToString(make([]byte, 32)), "")
	if err != nil {
		t.Fatal(err)
	}
	repo := NewPostgresFacebookLiveBindingRepository(db, keyring)
	request := domain.FacebookLiveBindingRequest{TenantID: os.Getenv("LIVENTO_012_BINDING_TENANT"), SessionID: session,
		PlatformConnectionID: os.Getenv("LIVENTO_012_BINDING_CONNECTION"), PageID: os.Getenv("LIVENTO_012_BINDING_PAGE")}
	binding, acquired, err := repo.ReserveFacebookLiveBinding(t.Context(), request)
	if err != nil || !acquired {
		t.Fatalf("reserve: %+v %v %v", binding, acquired, err)
	}
	binding, err = repo.CompleteFacebookLiveBinding(t.Context(), binding.ID, "live-"+session, "rtmps://example.invalid/test-only", "UNPUBLISHED", "bound", "test-owner")
	if err != nil || binding.State != "bound" {
		t.Fatalf("complete: %+v %v", binding, err)
	}
}

// Invoked by the stream HTTP integration suite: one real collector
// eligibility pass over the isolated 012 database.
func TestFacebook012CollectorEligibilityFixture(t *testing.T) {
	if os.Getenv("LIVENTO_012_COLLECTOR_PASS") != "1" {
		t.Skip("only invoked by the 012 stream integration suite")
	}
	raw := os.Getenv("LIVENTO_STREAM_TEST_DATABASE_URL")
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost") || parsed.Path != "/livento_p0_fb_012_test" {
		t.Fatal("fixture requires the isolated 012 database")
	}
	db, err := pgxpool.New(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	if _, err := NewPostgresLiveCommentBindingRepository(db).EnsureEligibleFacebookBindings(t.Context(), now, now.Add(-10*time.Second), 1000); err != nil {
		t.Fatal(err)
	}
}
