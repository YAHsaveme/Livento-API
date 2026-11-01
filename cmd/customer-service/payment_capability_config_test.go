package main

import (
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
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
