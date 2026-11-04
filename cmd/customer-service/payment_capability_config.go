package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
)

// loadPaymentCapabilityConfig reads only public metadata and explicit new-checkout policy.
func loadPaymentCapabilityConfig(getenv func(string) string) (usecase.Config, error) {
	result := usecase.Config{
		CheckoutProviders: map[string]bool{
			domain.PaymentProviderMoMo:  false,
			domain.PaymentProviderPayOS: false,
		},
		DefaultCheckoutProvider: strings.ToLower(strings.TrimSpace(getenv("PAYMENT_DEFAULT_PROVIDER"))),
		ProviderPublicConfig:    map[string]domain.PaymentProviderPublicConfig{},
	}
	for key, id := range map[string]string{"MOMO_ENABLED": domain.PaymentProviderMoMo, "PAYOS_ENABLED": domain.PaymentProviderPayOS} {
		switch strings.ToLower(strings.TrimSpace(getenv(key))) {
		case "", "false":
		case "true":
			result.CheckoutProviders[id] = true
		default:
			return usecase.Config{}, fmt.Errorf("payment provider enabled flag must be true or false")
		}
	}
	raw := strings.TrimSpace(getenv("PAYMENT_PROVIDER_PUBLIC_CONFIG"))
	if raw == "" {
		// Legacy S1 has no public metadata env. Trust only PayOS' checkout domain.
		// Provider.Enabled still requires credentials; this flag only permits new checkout.
		if result.CheckoutProviders[domain.PaymentProviderPayOS] {
			result.ProviderPublicConfig[domain.PaymentProviderPayOS] = domain.PaymentProviderPublicConfig{
				DisplayLabel: "PayOS", CheckoutHostSuffixes: []string{"payos.vn"},
			}
			if result.DefaultCheckoutProvider == "" {
				result.DefaultCheckoutProvider = domain.PaymentProviderPayOS
			}
		}
		return result, nil
	}

	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return usecase.Config{}, fmt.Errorf("PAYMENT_PROVIDER_PUBLIC_CONFIG must be a JSON object of public provider metadata")
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return usecase.Config{}, fmt.Errorf("PAYMENT_PROVIDER_PUBLIC_CONFIG is invalid")
		}
		key, ok := token.(string)
		if !ok {
			return usecase.Config{}, fmt.Errorf("PAYMENT_PROVIDER_PUBLIC_CONFIG is invalid")
		}
		id := strings.ToLower(strings.TrimSpace(key))
		if _, supported := result.CheckoutProviders[id]; !supported {
			return usecase.Config{}, fmt.Errorf("PAYMENT_PROVIDER_PUBLIC_CONFIG contains an unsupported provider id")
		}
		if _, exists := result.ProviderPublicConfig[id]; exists {
			return usecase.Config{}, fmt.Errorf("PAYMENT_PROVIDER_PUBLIC_CONFIG contains duplicate normalized provider ids")
		}
		var metadata domain.PaymentProviderPublicConfig
		if err := decoder.Decode(&metadata); err != nil {
			return usecase.Config{}, fmt.Errorf("PAYMENT_PROVIDER_PUBLIC_CONFIG contains invalid public metadata")
		}
		result.ProviderPublicConfig[id] = usecase.NormalizeProviderPublicConfig(metadata)
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return usecase.Config{}, fmt.Errorf("PAYMENT_PROVIDER_PUBLIC_CONFIG is invalid")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return usecase.Config{}, fmt.Errorf("PAYMENT_PROVIDER_PUBLIC_CONFIG must contain one JSON object")
	}
	return result, nil
}
