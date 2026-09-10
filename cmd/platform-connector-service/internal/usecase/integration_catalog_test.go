package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type catalogRepo struct {
	connections []*domain.PlatformConnection
	platform    string
	tenantID    string
}

type catalogClock struct{ now time.Time }

func (c catalogClock) Now() time.Time { return c.now }

func (r *catalogRepo) ListConnections(_ context.Context, tenantID, platform string) ([]*domain.PlatformConnection, error) {
	r.tenantID, r.platform = tenantID, platform
	if platform == "" {
		return r.connections, nil
	}
	filtered := make([]*domain.PlatformConnection, 0)
	for _, connection := range r.connections {
		if connection.Platform == platform {
			filtered = append(filtered, connection)
		}
	}
	return filtered, nil
}

func TestPlatformIntegrationCatalogReportsConnectionsAndApproval(t *testing.T) {
	repo := &catalogRepo{connections: []*domain.PlatformConnection{
		{ID: "conn-1", Platform: domain.PlatformYouTube, Status: domain.ConnectionStatusActive},
		{ID: "conn-2", Platform: domain.PlatformYouTube, Status: domain.ConnectionStatusExpired},
	}}
	clock := catalogClock{now: time.Date(2026, 7, 14, 8, 0, 0, 0, time.UTC)}
	service := NewPlatformIntegrationService(repo, map[string]PlatformRuntimeConfig{
		domain.PlatformYouTube: {CredentialsConfigured: true, WebhookConfigured: true, RTMPEnabled: true, PartnerApproved: true},
	}, clock)

	catalog, err := service.Catalog(context.Background(), "tenant-1")
	if err != nil {
		t.Fatalf("Catalog() error = %v", err)
	}
	if len(catalog.Items) != 13 {
		t.Fatalf("items = %d, want 13", len(catalog.Items))
	}
	if repo.tenantID != "tenant-1" || repo.platform != "" {
		t.Fatalf("repository filter = (%q, %q)", repo.tenantID, repo.platform)
	}

	youtube := findIntegration(t, catalog.Items, domain.PlatformYouTube)
	if youtube.State != domain.IntegrationStateConnected || youtube.ActiveConnectionCount != 1 || youtube.ConnectionCount != 2 {
		t.Fatalf("youtube status = %+v", youtube)
	}
	shopee := findIntegration(t, catalog.Items, domain.PlatformShopee)
	if shopee.State != domain.IntegrationStateRequiresPartnerApproval {
		t.Fatalf("shopee state = %q", shopee.State)
	}
}

func TestPlatformIntegrationReadinessNormalizesAliases(t *testing.T) {
	repo := &catalogRepo{}
	service := NewPlatformIntegrationService(repo, map[string]PlatformRuntimeConfig{
		domain.PlatformInstagram: {RTMPEnabled: true, PartnerApproved: true},
	}, catalogClock{now: time.Now()})

	status, err := service.Readiness(context.Background(), "tenant-1", "instagram-live")
	if err != nil {
		t.Fatalf("Readiness() error = %v", err)
	}
	if status.Platform.ID != domain.PlatformInstagram || status.State != domain.IntegrationStateManualSetup {
		t.Fatalf("status = %+v", status)
	}
}

func TestPlatformIntegrationReadinessRejectsUnknownPlatform(t *testing.T) {
	service := NewPlatformIntegrationService(&catalogRepo{}, nil, catalogClock{now: time.Now()})
	if _, err := service.Readiness(context.Background(), "tenant-1", "unknown-network"); err == nil {
		t.Fatal("Readiness() error = nil, want unsupported platform")
	}
}

func TestPlatformIntegrationReadinessLocksActivePartnerConnectionUntilApproved(t *testing.T) {
	repo := &catalogRepo{connections: []*domain.PlatformConnection{
		{ID: "conn-1", Platform: domain.PlatformShopee, Status: domain.ConnectionStatusActive},
	}}
	service := NewPlatformIntegrationService(repo, map[string]PlatformRuntimeConfig{
		domain.PlatformShopee: {CredentialsConfigured: true, RTMPEnabled: true},
	}, catalogClock{now: time.Now()})

	status, err := service.Readiness(context.Background(), "tenant-1", domain.PlatformShopee)
	if err != nil {
		t.Fatalf("Readiness() error = %v", err)
	}
	if status.ActiveConnectionCount != 1 {
		t.Fatalf("active connections = %d, want 1", status.ActiveConnectionCount)
	}
	if status.State != domain.IntegrationStateRequiresPartnerApproval {
		t.Fatalf("state = %q, want %q", status.State, domain.IntegrationStateRequiresPartnerApproval)
	}
}

func findIntegration(t *testing.T, items []domain.PlatformIntegrationStatus, platform string) domain.PlatformIntegrationStatus {
	t.Helper()
	for _, item := range items {
		if item.Platform.ID == platform {
			return item
		}
	}
	t.Fatalf("platform %q not found", platform)
	return domain.PlatformIntegrationStatus{}
}
