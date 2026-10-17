package usecase

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/analytics-service/internal/domain"
)

func TestWebTrafficCollectRejectsRawIPUTMLabels(t *testing.T) {
	now := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	publicIPv4 := net.IPv4(8, 8, 8, 8).String()
	// Build synthetic addresses without including them in test names or failures.
	addresses := []struct{ name, value string }{
		{"ipv4_public", publicIPv4},
		{"ipv4_loopback", net.IPv4(127, 0, 0, 1).String()},
		{"ipv4_private", net.IPv4(10, 0, 0, 1).String()},
		{"ipv4_trimmed", " \t" + publicIPv4 + "\n"},
		{"ipv6_documentation", net.IP{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}.String()},
		{"ipv6_loopback", net.IPv6loopback.String()},
		{"ipv6_mapped", "::ffff:" + publicIPv4},
	}
	fields := []struct {
		name string
		set  func(*domain.WebTrafficInputEvent, string)
	}{
		{"utm_source", func(event *domain.WebTrafficInputEvent, value string) { event.UTMSource = value }},
		{"utm_medium", func(event *domain.WebTrafficInputEvent, value string) { event.UTMMedium = value }},
		{"utm_campaign", func(event *domain.WebTrafficInputEvent, value string) { event.UTMCampaign = value }},
	}
	for _, field := range fields {
		t.Run(field.name, func(t *testing.T) {
			for _, address := range addresses {
				t.Run(address.name, func(t *testing.T) {
					repository := &webTrafficRepositoryStub{}
					service := NewWebTrafficService(repository, "tenant-public", "livento-web", strings.Repeat("s", 32), time.Second, func() time.Time { return now })
					event := utmPrivacyInputEvent(now)
					field.set(&event, address.value)
					accepted, err := service.Collect(context.Background(), "synthetic-visitor", domain.WebTrafficBatch{Events: []domain.WebTrafficInputEvent{event}})
					if !errors.Is(err, domain.ErrInvalidWebTraffic) {
						t.Error("expected invalid web traffic error for raw IP UTM label")
					}
					if accepted != 0 || len(repository.events) != 0 {
						t.Errorf("rejected UTM label reached persistence: accepted=%d stored=%d; want zero", accepted, len(repository.events))
					}
					if err != nil && (strings.Contains(err.Error(), strings.TrimSpace(address.value)) || len(err.Error()) > 160) {
						t.Error("invalid UTM error must be generic and bounded")
					}
				})
			}
		})
	}
}

func TestWebTrafficCollectAcceptsOrdinaryUTMLabels(t *testing.T) {
	now := time.Date(2026, 10, 17, 9, 0, 0, 0, time.UTC)
	repository := &webTrafficRepositoryStub{}
	service := NewWebTrafficService(repository, "tenant-public", "livento-web", strings.Repeat("s", 32), time.Second, func() time.Time { return now })
	event := utmPrivacyInputEvent(now)
	event.UTMSource, event.UTMMedium, event.UTMCampaign = " Google ", " CPC ", " spring_sale "
	accepted, err := service.Collect(context.Background(), "synthetic-visitor", domain.WebTrafficBatch{Events: []domain.WebTrafficInputEvent{event}})
	if err != nil || accepted != 1 || len(repository.events) != 1 {
		t.Fatalf("ordinary UTM labels not persisted: accepted=%d stored=%d", accepted, len(repository.events))
	}
	stored := repository.events[0]
	if stored.UTMSource != "google" || stored.UTMMedium != "cpc" || stored.UTMCampaign != "spring_sale" {
		t.Error("ordinary UTM label normalization changed")
	}
}

func utmPrivacyInputEvent(now time.Time) domain.WebTrafficInputEvent {
	return domain.WebTrafficInputEvent{
		EventID: "8ad6815c-0b54-4aa8-96c8-8c7896fbce60", EventType: "page_view",
		SessionID: "69add858-13ec-43bb-8c3c-ae056a79d590", Path: "/",
		DeviceClass: "desktop", OccurredAt: now,
		UTMSource: "google", UTMMedium: "cpc", UTMCampaign: "spring_sale",
	}
}
