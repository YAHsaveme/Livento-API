package usecase

import (
	"net"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// NormalizeProviderPublicConfig returns a fresh value containing valid public trust metadata.
// Invalid suffixes never become trusted, even when Config was constructed without the env loader.
func NormalizeProviderPublicConfig(input domain.PaymentProviderPublicConfig) domain.PaymentProviderPublicConfig {
	out := domain.PaymentProviderPublicConfig{DisplayLabel: strings.TrimSpace(input.DisplayLabel), CheckoutHostSuffixes: []string{}}
	seen := map[string]bool{}
	for _, raw := range input.CheckoutHostSuffixes {
		host := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), ".")
		if !validCheckoutHostSuffix(host) || seen[host] {
			continue
		}
		seen[host] = true
		out.CheckoutHostSuffixes = append(out.CheckoutHostSuffixes, host)
	}
	return out
}

func validCheckoutHostSuffix(host string) bool {
	if !strings.Contains(host, ".") || len(host) > 253 || net.ParseIP(host) != nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	finalLabel := host[strings.LastIndexByte(host, '.')+1:]
	return strings.ContainsAny(finalLabel, "abcdefghijklmnopqrstuvwxyz")
}

func (u *CustomerUsecase) providerCapability(id string, provider domain.PaymentProvider) domain.PaymentProviderCapability {
	metadata := NormalizeProviderPublicConfig(u.config.ProviderPublicConfig[id])
	result := domain.PaymentProviderCapability{ID: id, DisplayLabel: metadata.DisplayLabel, Enabled: provider != nil && provider.Enabled(), CheckoutHostSuffixes: metadata.CheckoutHostSuffixes}
	result.CheckoutAvailable = result.Enabled && u.checkoutAllowed(id) && metadata.DisplayLabel != "" && len(metadata.CheckoutHostSuffixes) > 0
	if !result.CheckoutAvailable {
		result.UnavailableReason = "Thanh toán hiện chưa khả dụng"
	}
	return result
}

func (u *CustomerUsecase) PaymentCapabilities() domain.PaymentCapabilities {
	result := domain.PaymentCapabilities{Version: 1, ObservedAt: time.Now().UTC(), Providers: []domain.PaymentProviderCapability{}}
	ids := make([]string, 0, len(u.providers))
	for id := range u.providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		provider := u.providerCapability(id, u.providers[id])
		result.Providers = append(result.Providers, provider)
		if provider.CheckoutAvailable {
			result.CheckoutEnabled = true
			if id == u.config.DefaultCheckoutProvider {
				selected := id
				result.DefaultProvider = &selected
			}
		}
	}
	return result
}

// trustedCheckoutURL checks the provider response against server-owned public trust metadata.
func trustedCheckoutURL(raw string, suffixes []string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" || (parsed.Port() != "" && parsed.Port() != "443") {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if !validCheckoutHostSuffix(host) || strings.HasSuffix(parsed.Host, ":") {
		return false
	}
	for _, suffix := range suffixes {
		if validCheckoutHostSuffix(suffix) && (host == suffix || strings.HasSuffix(host, "."+suffix)) {
			return true
		}
	}
	return false
}
