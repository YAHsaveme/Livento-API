package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/tiktok"
)

type recoveringTikTokRepo struct {
	fakePlatformRepo
	claims      []*domain.WebhookReplayClaim
	claimErr    error
	claimCalls  int
	maxAttempts int
}

func (r *recoveringTikTokRepo) ClaimNextTikTokWebhook(_ context.Context, now, until time.Time, maxAttempts int) (*domain.WebhookReplayClaim, error) {
	r.claimCalls++
	r.maxAttempts = maxAttempts
	if !until.After(now) {
		return nil, errors.New("invalid lease")
	}
	if r.claimErr != nil {
		return nil, r.claimErr
	}
	if len(r.claims) == 0 {
		return nil, nil
	}
	claim := r.claims[0]
	r.claims = r.claims[1:]
	r.webhookStates[claim.Claim.EventID] = &fakeWebhookState{status: domain.WebhookProcessingInProgress, claimToken: claim.Claim.ClaimToken, attempt: claim.Claim.Attempt}
	return claim, nil
}
func recoveryRepo() *recoveringTikTokRepo {
	return &recoveringTikTokRepo{fakePlatformRepo: fakePlatformRepo{
		webhookStates:  map[string]*fakeWebhookState{},
		tokensByOpenID: map[string]*domain.StoredConnectionTokens{"open": {ConnectionID: "connection", TenantID: "tenant"}},
	}, claims: []*domain.WebhookReplayClaim{{
		Event: domain.WebhookEventRecord{Platform: domain.PlatformTikTok, EventType: tiktok.EventAuthorizationRemoved, UserOpenID: "open", Payload: map[string]any{"content": `{"reason":1}`, "create_time": fixedClock{}.Now().Unix()}},
		Claim: domain.WebhookEventClaim{EventID: "retained-event", ClaimToken: "new-lease", Attempt: 2},
	}}}
}
func TestTikTokRecoveryReplaysPersistedClaimWithoutProviderRedelivery(t *testing.T) {
	repo := recoveryRepo()
	worker, err := NewTikTokWebhookRecovery(repo, nil, DefaultTikTokWebhookRecoveryOptions(), fixedClock{})
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !repo.disconnected || repo.webhookStates["retained-event"].status != domain.WebhookProcessingProcessed {
		t.Fatal("retained event not completed")
	}
	if len(repo.events) != 0 {
		t.Fatal("recovery incorrectly inserted a second event")
	}
	if repo.maxAttempts != 12 {
		t.Fatalf("attempt bound=%d", repo.maxAttempts)
	}
	if err := repo.MarkWebhookEventProcessed(t.Context(), "retained-event", "old-lease", time.Now()); !errors.Is(err, domain.ErrWebhookProcessingClaimLost) {
		t.Fatal("stale lease was accepted")
	}
}
func TestTikTokRecoveryRetainsFailedSideEffectsAndHonorsBatchLimit(t *testing.T) {
	repo := recoveryRepo()
	repo.disconnectFailures = 1
	options := DefaultTikTokWebhookRecoveryOptions()
	options.BatchSize = 1
	worker, _ := NewTikTokWebhookRecovery(repo, nil, options, fixedClock{})
	if err := worker.sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if repo.webhookStates["retained-event"].status != domain.WebhookProcessingFailed || repo.claimCalls != 1 {
		t.Fatal("failure retry state or batch bound lost")
	}
}
func TestTikTokRecoveryPropagatesScanFailureAndStopsOnCancellation(t *testing.T) {
	repo := recoveryRepo()
	repo.claimErr = errors.New("storage unavailable")
	worker, _ := NewTikTokWebhookRecovery(repo, nil, DefaultTikTokWebhookRecoveryOptions(), fixedClock{})
	if err := worker.sweep(t.Context()); !errors.Is(err, repo.claimErr) {
		t.Fatalf("error=%v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if worker.Ready() {
		t.Fatal("stopped worker reported ready")
	}
}
