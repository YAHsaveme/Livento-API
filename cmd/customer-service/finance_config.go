package main

import (
	"strings"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

// approvedBeneficiaries parses LIVENTO_FINANCE_APPROVED_BENEFICIARY_ACCOUNTS: the receiving bank accounts the owner has
// approved for collection, comma separated. They are configuration, never source code. Values shorter than 6
// characters after normalization are ignored (no real account number is that short; this also keeps a "last four"
// string from being configured by mistake).
func approvedBeneficiaries(raw string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		if n := domain.NormalizeAccount(part); len(n) >= 6 && len(n) <= 34 {
			out[n] = true
		}
	}
	return out
}
