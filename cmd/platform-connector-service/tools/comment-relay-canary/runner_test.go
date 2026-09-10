package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

type fakeRelayAPI struct {
	mu             sync.Mutex
	grant          createdRelayGrant
	revoked        bool
	ingested       map[string]int
	revokeCalls    int
	managementList []relayGrant
	listErr        error
}

func newFakeRelayAPI() *fakeRelayAPI {
	return &fakeRelayAPI{
		grant: createdRelayGrant{
			Grant:      relayGrant{ID: validSessionID, ExpiresAt: time.Now().Add(time.Hour)},
			Token:      "lcr_test-token",
			IngestPath: "/api/v1/comment-relay/messages",
		},
		ingested: make(map[string]int),
	}
}

func (f *fakeRelayAPI) Health(context.Context) error { return nil }
func (f *fakeRelayAPI) CreateGrant(context.Context, string, string) (createdRelayGrant, error) {
	f.managementList = []relayGrant{f.grant.Grant}
	return f.grant, nil
}
func (f *fakeRelayAPI) ListGrants(context.Context, string, string) ([]relayGrant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.managementList, f.listErr
}

func TestProbeRunnerCleansUpGrantWhenVerificationFails(t *testing.T) {
	api := newFakeRelayAPI()
	api.listErr = errors.New("staging database unavailable")
	config := probeConfig{
		TenantID:       "tenant-1",
		SessionID:      validSessionID,
		Messages:       1,
		Concurrency:    1,
		TargetRPS:      1,
		RequestTimeout: time.Second,
		P95Threshold:   time.Second,
		MaxErrorRate:   0,
		Source:         "desktop_companion",
	}
	_, err := newProbeRunner(api, io.Discard).Run(context.Background(), config)
	if err == nil {
		t.Fatal("Run() unexpectedly succeeded")
	}
	if api.revokeCalls != 1 || !api.revoked {
		t.Fatalf("cleanup revoke calls = %d, revoked = %v", api.revokeCalls, api.revoked)
	}
}
func (f *fakeRelayAPI) Ingest(_ context.Context, _ string, message relayMessage) (relayIngestResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revoked {
		return relayIngestResult{}, &probeAPIError{StatusCode: http.StatusUnauthorized, Code: "COMMENT_RELAY_UNAUTHORIZED", Message: "invalid"}
	}
	f.ingested[message.ExternalMessageID]++
	grant := f.managementList[0]
	grant.MessageCount++
	f.managementList[0] = grant
	return relayIngestResult{Duplicate: f.ingested[message.ExternalMessageID] > 1}, nil
}
func (f *fakeRelayAPI) RevokeGrant(context.Context, string, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokeCalls++
	f.revoked = true
	now := time.Now()
	grant := f.grant.Grant
	grant.RevokedAt = &now
	f.managementList = []relayGrant{grant}
	return nil
}

func TestProbeRunnerVerifiesLoadIdempotencyAndRevocation(t *testing.T) {
	api := newFakeRelayAPI()
	config := probeConfig{
		TenantID:       "tenant-1",
		SessionID:      validSessionID,
		Messages:       3,
		Concurrency:    2,
		TargetRPS:      20,
		RequestTimeout: time.Second,
		P95Threshold:   time.Second,
		MaxErrorRate:   0,
		Source:         "tiktok_studio_companion",
	}
	metrics, err := newProbeRunner(api, io.Discard).Run(context.Background(), config)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if metrics.Succeeded != 3 || metrics.Failed != 0 {
		t.Fatalf("metrics = %+v", metrics)
	}
	if api.revokeCalls != 1 || !api.revoked {
		t.Fatalf("revoke calls = %d, revoked = %v", api.revokeCalls, api.revoked)
	}
}
