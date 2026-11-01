package usecase

import (
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func TestNormalizeProviderPublicConfigKeepsOnlySafeASCIIHostSuffixes(t *testing.T) {
	got := NormalizeProviderPublicConfig(domain.PaymentProviderPublicConfig{
		DisplayLabel: "  PayOS  ",
		CheckoutHostSuffixes: []string{
			".PAY.Example.COM", "pay.example.com", "localhost", "127.0.0.1",
			"-bad.example.com", "bad..example.com", "páy.example.com", "example",
		},
	})
	if got.DisplayLabel != "PayOS" {
		t.Fatalf("display label = %q", got.DisplayLabel)
	}
	if len(got.CheckoutHostSuffixes) != 1 || got.CheckoutHostSuffixes[0] != "pay.example.com" {
		t.Fatalf("safe normalized suffixes = %#v", got.CheckoutHostSuffixes)
	}
}

func TestPaymentCapabilitiesAdvertiseOnlyCheckoutReadyProviders(t *testing.T) {
	providers := map[string]domain.PaymentProvider{
		domain.PaymentProviderMoMo:  &fakeProvider{enabled: true},
		domain.PaymentProviderPayOS: &fakeProvider{enabled: true},
	}
	cfg := Config{
		CheckoutProviders:       map[string]bool{domain.PaymentProviderMoMo: true, domain.PaymentProviderPayOS: true},
		DefaultCheckoutProvider: domain.PaymentProviderMoMo,
		ProviderPublicConfig: map[string]domain.PaymentProviderPublicConfig{
			domain.PaymentProviderMoMo:  {DisplayLabel: "MoMo"},
			domain.PaymentProviderPayOS: {DisplayLabel: "PayOS", CheckoutHostSuffixes: []string{"pay.example.com"}},
		},
	}
	caps := newTestUsecase(&fakeRepo{}, providers, cfg).PaymentCapabilities()
	if caps.Version != 1 || !caps.CheckoutEnabled || caps.DefaultProvider != nil || len(caps.Providers) != 2 {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
	if caps.Providers[0].ID != domain.PaymentProviderMoMo || caps.Providers[0].CheckoutAvailable || caps.Providers[0].UnavailableReason == "" {
		t.Fatalf("MoMo must fail closed without host trust metadata: %+v", caps.Providers[0])
	}
	if caps.Providers[1].ID != domain.PaymentProviderPayOS || !caps.Providers[1].CheckoutAvailable {
		t.Fatalf("PayOS must be checkout-ready: %+v", caps.Providers[1])
	}

	cfg.DefaultCheckoutProvider = domain.PaymentProviderPayOS
	caps = newTestUsecase(&fakeRepo{}, providers, cfg).PaymentCapabilities()
	if caps.DefaultProvider == nil || *caps.DefaultProvider != domain.PaymentProviderPayOS {
		t.Fatalf("available configured default must be advertised: %+v", caps)
	}
}

func TestTrustedCheckoutURLUsesHTTPSAndHostBoundaries(t *testing.T) {
	trusted := []string{"pay.example.com"}
	for _, raw := range []string{
		"https://pay.example.com/x?next=https://evil.example",
		"https://checkout.pay.example.com/order/1",
		"https://pay.example.com:443/order/1",
	} {
		if !trustedCheckoutURL(raw, trusted) {
			t.Errorf("expected trusted URL: %s", raw)
		}
	}
	for _, raw := range []string{
		"http://pay.example.com/x",
		"https://evilpay.example.com/x",
		"https://user:pass@pay.example.com/x",
		"https://pay.example.com:8443/x",
		"https://127.0.0.1/x",
	} {
		if trustedCheckoutURL(raw, trusted) {
			t.Errorf("unexpected trusted URL: %s", raw)
		}
	}
}
