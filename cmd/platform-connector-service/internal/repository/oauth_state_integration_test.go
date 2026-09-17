package repository

import (
	"crypto/sha256"
	"errors"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"sync/atomic"
	"testing"
	"time"
)

func TestPostgresOAuthStateOneTimeAcrossReplicasAndIdentity(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, other := uuid.NewString(), uuid.NewString()
	if _, err := repo.db.Exec(t.Context(), "INSERT INTO tenants(id) VALUES ($1),($2)", tenant, other); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	state := "signed-state-fixture"
	platform := domain.PlatformTikTok
	if err := repo.RegisterOAuthState(t.Context(), platform, tenant, "actor", state, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(state))
	var stored []byte
	if err := repo.db.QueryRow(t.Context(), "SELECT state_hash FROM platform_oauth_states").Scan(&stored); err != nil || string(stored) != string(digest[:]) {
		t.Fatalf("digest=%x err=%v", stored, err)
	}
	for _, a := range [][4]string{{platform, other, "actor", state}, {platform, tenant, "other", state}, {domain.PlatformTikTokShop, tenant, "actor", state}, {platform, tenant, "actor", "unknown"}} {
		if err := repo.ConsumeOAuthState(t.Context(), a[0], a[1], a[2], a[3], now); !errors.Is(err, domain.ErrOAuthStateUnavailable) {
			t.Fatalf("identity mismatch: %v", err)
		}
	}
	var winners atomic.Int32
	results := make(chan error, 12)
	for range 12 {
		go func() {
			err := repo.ConsumeOAuthState(t.Context(), platform, tenant, "actor", state, now)
			if err == nil {
				winners.Add(1)
			}
			results <- err
		}()
	}
	for range 12 {
		if err := <-results; err != nil && !errors.Is(err, domain.ErrOAuthStateUnavailable) {
			t.Fatal(err)
		}
	}
	if winners.Load() != 1 {
		t.Fatalf("winners=%d", winners.Load())
	}
	if err := repo.RegisterOAuthState(t.Context(), platform, tenant, "actor", state, now.Add(time.Minute)); !errors.Is(err, domain.ErrOAuthStateUnavailable) {
		t.Fatalf("recreated consumed state: %v", err)
	}
	if err := repo.ConsumeOAuthState(t.Context(), platform, tenant, "actor", state, now); !errors.Is(err, domain.ErrOAuthStateUnavailable) {
		t.Fatalf("replayed state: %v", err)
	}
}
func TestPostgresOAuthStateExpiryAndCleanup(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant := uuid.NewString()
	now := time.Now().UTC()
	if _, err := repo.db.Exec(t.Context(), "INSERT INTO tenants(id) VALUES ($1)", tenant); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		state  string
		expiry time.Time
	}{{"old", now.Add(-25 * time.Hour)}, {"expired", now.Add(-time.Minute)}} {
		if err := repo.RegisterOAuthState(t.Context(), domain.PlatformTikTok, tenant, "actor", item.state, item.expiry); err != nil {
			t.Fatal(err)
		}
		if err := repo.ConsumeOAuthState(t.Context(), domain.PlatformTikTok, tenant, "actor", item.state, now.Add(-48*time.Hour)); !errors.Is(err, domain.ErrOAuthStateUnavailable) {
			t.Fatalf("database expiry bypassed: %v", err)
		}
	}
	if err := repo.RegisterOAuthState(t.Context(), domain.PlatformTikTok, tenant, "actor", "live", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := repo.db.QueryRow(t.Context(), "SELECT count(*) FROM platform_oauth_states").Scan(&count); err != nil || count != 2 {
		t.Fatalf("retained=%d err=%v", count, err)
	}
	if err := repo.ConsumeOAuthState(t.Context(), domain.PlatformTikTok, tenant, "actor", "live", now.Add(time.Minute)); !errors.Is(err, domain.ErrOAuthStateUnavailable) {
		t.Fatalf("exact expiry: %v", err)
	}
	if err := repo.ConsumeOAuthState(t.Context(), domain.PlatformTikTok, tenant, "actor", "live", now); err != nil {
		t.Fatal(err)
	}
}
