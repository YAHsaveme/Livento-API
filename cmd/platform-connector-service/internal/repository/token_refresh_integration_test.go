package repository

import (
	"context"
	"encoding/base64"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/platform-connector-service/internal/credential"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

func refreshTestConnection(t *testing.T, repo *postgresPlatformRepo) (string, string) {
	t.Helper()
	ring, err := credential.NewKeyring("test", base64.StdEncoding.EncodeToString(make([]byte, 32)), "")
	if err != nil {
		t.Fatal(err)
	}
	repo.keyring = ring
	tenant, connection := uuid.NewString(), uuid.NewString()
	if _, err := repo.db.Exec(t.Context(), "INSERT INTO tenants(id) VALUES($1)", tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.db.Exec(t.Context(), `INSERT INTO platform_connections(id,tenant_id,platform,external_account_id,access_token,refresh_token,token_expires_at,metadata) VALUES($1,$2,'tiktok',$2::uuid::text,'old-access','old-refresh',CURRENT_TIMESTAMP - INTERVAL '1 minute','{"scopes":["video.publish"],"authorization_granted_at_unix":1}')`, connection, tenant); err != nil {
		t.Fatal(err)
	}
	return tenant, connection
}

func TestPostgresTokenRefreshSerializesReplicas(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	var calls atomic.Int32
	var wg sync.WaitGroup
	failures := make(chan error, 12)
	start := make(chan struct{})
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			tokens, err := repo.WithConnectionTokenRefresh(t.Context(), tenant, connection, func(ctx context.Context, current *domain.StoredConnectionTokens) (bool, error) {
				if current.AccessExpiresAt.After(time.Now()) {
					return false, nil
				}
				calls.Add(1)
				current.AccessToken, current.RefreshToken, current.Scope = "rotated-access", "rotated-refresh", "user.info.basic"
				current.AccessExpiresAt = time.Now().Add(time.Hour)
				return true, nil
			})
			if err == nil && (tokens.AccessToken != "rotated-access" || tokens.RefreshToken != "rotated-refresh" || tokens.Scope != "user.info.basic") {
				err = errors.New("replica did not read committed rotation")
			}
			failures <- err
		}()
	}
	close(start)
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("refresh calls=%d", calls.Load())
	}
	var rawAccess, rawRefresh string
	var cipherAccess, cipherRefresh []byte
	if err := repo.db.QueryRow(t.Context(), "SELECT COALESCE(access_token,''),COALESCE(refresh_token,''),access_token_ciphertext,refresh_token_ciphertext FROM platform_connections WHERE id=$1", connection).Scan(&rawAccess, &rawRefresh, &cipherAccess, &cipherRefresh); err != nil {
		t.Fatal(err)
	}
	if rawAccess != "" || rawRefresh != "" || len(cipherAccess) == 0 || len(cipherRefresh) == 0 {
		t.Fatal("rotation was not stored exclusively encrypted")
	}
}

func TestPostgresTokenRefreshRevokeDoesNotWaitOrRevive(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := repo.WithConnectionTokenRefresh(t.Context(), tenant, connection, func(ctx context.Context, current *domain.StoredConnectionTokens) (bool, error) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return false, ctx.Err()
			}
			current.AccessToken = "stale-rotated-access"
			return true, nil
		})
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not acquire lock")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	err := repo.RevokeTikTokAuthorization(ctx, tenant, time.Now())
	cancel()
	close(release)
	refreshErr := <-done
	if err != nil {
		t.Fatalf("revoke blocked: %v", err)
	}
	if !errors.Is(refreshErr, domain.ErrConnectionNotFound) {
		t.Fatalf("stale refresh accepted: %v", refreshErr)
	}
	tokens, err := repo.GetConnectionTokens(t.Context(), tenant, connection)
	if err != nil {
		t.Fatal(err)
	}
	if tokens.Status != domain.ConnectionStatusDisconnected || tokens.AccessToken != "" || tokens.RefreshToken != "" {
		t.Fatal("revoked credentials restored")
	}
}

func TestPostgresTokenRefreshFailureReleasesLockAndCancellationPersists(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant, connection := refreshTestConnection(t, repo)
	// A one-connection pool catches recursive pool acquisition while holding the lock.
	cfg := repo.db.Config()
	cfg.MaxConns = 1
	cfg.MinConns = 0
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	single := &postgresPlatformRepo{db: pool, keyring: repo.keyring}
	failed := errors.New("provider unavailable")
	_, err = single.WithConnectionTokenRefresh(t.Context(), tenant, connection, func(context.Context, *domain.StoredConnectionTokens) (bool, error) { return false, failed })
	if !errors.Is(err, failed) {
		t.Fatalf("provider failure=%v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = single.WithConnectionTokenRefresh(ctx, tenant, connection, func(work context.Context, current *domain.StoredConnectionTokens) (bool, error) {
		cancel()
		if work.Err() != nil {
			return false, errors.New("browser cancellation abandoned token storage")
		}
		deadline, ok := work.Deadline()
		if !ok || time.Until(deadline) > 36*time.Second {
			return false, errors.New("detached refresh lacks bounded deadline")
		}
		current.AccessToken = "survived-cancellation"
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := single.GetConnectionTokens(t.Context(), tenant, connection)
	if err != nil || tokens.AccessToken != "survived-cancellation" {
		t.Fatalf("rotation not persisted: %v", err)
	}
}

func TestPostgresTokenRefreshDifferentAccountsDoNotSerialize(t *testing.T) {
	repo := isolatedTikTokRepository(t)
	tenant1, connection1 := refreshTestConnection(t, repo)
	tenant2, connection2 := refreshTestConnection(t, repo)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan error, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, ids := range [][2]string{{tenant1, connection1}, {tenant2, connection2}} {
		go func() {
			_, err := repo.WithConnectionTokenRefresh(ctx, ids[0], ids[1], func(work context.Context, current *domain.StoredConnectionTokens) (bool, error) {
				entered <- struct{}{}
				select {
				case <-release:
					return false, nil
				case <-ctx.Done():
					return false, ctx.Err()
				}
			})
			done <- err
		}()
	}
	both := true
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			both = false
		}
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if !both {
		t.Fatal("independent accounts shared a refresh lock")
	}
}
