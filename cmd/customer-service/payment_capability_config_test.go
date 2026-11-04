package main

import (
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/payment"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
)

func envGetter(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestPaymentCapabilityConfigDefaultsToCheckoutDisabled(t *testing.T) {
	cfg, err := loadPaymentCapabilityConfig(envGetter(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CheckoutProviders[domain.PaymentProviderMoMo] || cfg.CheckoutProviders[domain.PaymentProviderPayOS] || cfg.DefaultCheckoutProvider != "" || len(cfg.ProviderPublicConfig) != 0 {
		t.Fatalf("payment config must fail closed by default: %+v", cfg)
	}
}

func TestPaymentCapabilityConfigParsesAndNormalizesPublicMetadata(t *testing.T) {
	cfg, err := loadPaymentCapabilityConfig(envGetter(map[string]string{
		"MOMO_ENABLED":                   "true",
		"PAYOS_ENABLED":                  "false",
		"PAYMENT_DEFAULT_PROVIDER":       "  MOMO ",
		"PAYMENT_PROVIDER_PUBLIC_CONFIG": `{"MoMo":{"display_label":" MoMo ","checkout_host_suffixes":[".PAY.MOMO.VN","pay.momo.vn","localhost"]}}`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	meta := cfg.ProviderPublicConfig[domain.PaymentProviderMoMo]
	if !cfg.CheckoutProviders[domain.PaymentProviderMoMo] || cfg.CheckoutProviders[domain.PaymentProviderPayOS] || cfg.DefaultCheckoutProvider != domain.PaymentProviderMoMo {
		t.Fatalf("unexpected switches/default: %+v", cfg)
	}
	if meta.DisplayLabel != "MoMo" || len(meta.CheckoutHostSuffixes) != 1 || meta.CheckoutHostSuffixes[0] != "pay.momo.vn" {
		t.Fatalf("unexpected normalized metadata: %+v", meta)
	}
}

func TestPaymentCapabilityConfigRejectsAmbiguousOrUnsupportedInput(t *testing.T) {
	cases := []map[string]string{
		{"MOMO_ENABLED": "yes"},
		{"PAYMENT_PROVIDER_PUBLIC_CONFIG": `{"stripe":{"display_label":"Stripe","checkout_host_suffixes":["stripe.example.com"]}}`},
		{"PAYMENT_PROVIDER_PUBLIC_CONFIG": `{"momo":{"display_label":"MoMo","checkout_host_suffixes":[],"secret":"no"}}`},
		{"PAYMENT_PROVIDER_PUBLIC_CONFIG": `{"momo":{"display_label":"MoMo","checkout_host_suffixes":[]},"MoMo":{"display_label":"Again","checkout_host_suffixes":[]}}`},
		{"PAYMENT_PROVIDER_PUBLIC_CONFIG": `{"momo":{"display_label":"MoMo","checkout_host_suffixes":[]}} {}`},
	}
	for i, values := range cases {
		if _, err := loadPaymentCapabilityConfig(envGetter(values)); err == nil {
			t.Errorf("case %d must be rejected", i)
		}
	}
}

func TestLegacyPayOSPublicMetadata(t *testing.T) {
	for _, raw := range []string{"", "  "} {
		cfg, err := loadPaymentCapabilityConfig(envGetter(map[string]string{"PAYOS_ENABLED": "true", "PAYMENT_PROVIDER_PUBLIC_CONFIG": raw}))
		if err != nil {
			t.Fatal(err)
		}
		meta := cfg.ProviderPublicConfig[domain.PaymentProviderPayOS]
		if cfg.DefaultCheckoutProvider != "payos" || meta.DisplayLabel != "PayOS" || len(meta.CheckoutHostSuffixes) != 1 || meta.CheckoutHostSuffixes[0] != "payos.vn" || cfg.CheckoutProviders[domain.PaymentProviderMoMo] {
			t.Fatalf("unsafe legacy defaults: %+v", cfg)
		}
	}
	for _, raw := range []string{"{}", `{"payos":{"display_label":"Custom","checkout_host_suffixes":[]}}`} {
		cfg, err := loadPaymentCapabilityConfig(envGetter(map[string]string{"PAYOS_ENABLED": "true", "PAYMENT_PROVIDER_PUBLIC_CONFIG": raw}))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.DefaultCheckoutProvider != "" || len(cfg.ProviderPublicConfig["payos"].CheckoutHostSuffixes) != 0 {
			t.Fatalf("explicit metadata overridden: %+v", cfg)
		}
	}
	for _, raw := range []string{"null", "[", "{"} {
		if _, err := loadPaymentCapabilityConfig(envGetter(map[string]string{"PAYOS_ENABLED": "true", "PAYMENT_PROVIDER_PUBLIC_CONFIG": raw})); err == nil {
			t.Fatalf("malformed metadata accepted: %q", raw)
		}
	}
}

func TestLegacyS1CapabilitiesRequireFlagAndCredentials(t *testing.T) {
	for _, enabled := range []string{"", "false", "true"} {
		for _, credentials := range []bool{false, true} {
			cfg, err := loadPaymentCapabilityConfig(envGetter(map[string]string{"PAYOS_ENABLED": enabled}))
			if err != nil {
				t.Fatal(err)
			}
			pc := payment.PayOSConfig{Endpoint: "https://api-merchant.payos.vn"}
			if credentials {
				pc.ClientID = "test-client"
				pc.APIKey = "test-key"
				pc.ChecksumKey = "test-checksum"
			}
			provider := payment.NewPayOS(pc)
			caps := usecase.NewCustomerUsecase(nil, nil, map[string]domain.PaymentProvider{"payos": provider}, nil, cfg).PaymentCapabilities()
			want := enabled == "true" && credentials
			if caps.CheckoutEnabled != want || caps.Providers[0].CheckoutAvailable != want {
				t.Fatalf("flag=%q credentials=%v: %+v", enabled, credentials, caps)
			}
			if want && (caps.DefaultProvider == nil || *caps.DefaultProvider != "payos") {
				t.Fatalf("missing legacy default: %+v", caps)
			}
			if !want && caps.DefaultProvider != nil {
				t.Fatalf("disabled default advertised: %+v", caps)
			}
			if provider.Enabled() != credentials {
				t.Fatal("new checkout policy suppressed issued-link operations")
			}
		}
	}
}
