package main

import (
	"os"
	"strings"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
)

// receiptsConfigFromEnv reads the receipt switch, the seller identity printed on receipts and the team mailboxes that
// receive a copy. Identity comes only from configuration (LIVENTO_RECEIPT_ISSUER_*); nothing is defaulted or invented.
func receiptsConfigFromEnv() usecase.ReceiptsConfig {
	var mailboxes []string
	for _, part := range strings.Split(os.Getenv("LIVENTO_RECEIPT_FINANCE_EMAILS"), ",") {
		if part = strings.TrimSpace(part); part != "" {
			mailboxes = append(mailboxes, part)
		}
	}
	return usecase.ReceiptsConfig{
		Enabled: config.GetEnvBool("LIVENTO_RECEIPTS_ENABLED", false),
		Issuer: usecase.ReceiptIssuer{
			Name:         strings.TrimSpace(os.Getenv("LIVENTO_RECEIPT_ISSUER_NAME")),
			ContactEmail: strings.TrimSpace(os.Getenv("LIVENTO_RECEIPT_ISSUER_CONTACT_EMAIL")),
			Website:      strings.TrimSpace(os.Getenv("LIVENTO_RECEIPT_ISSUER_WEBSITE")),
			Address:      strings.TrimSpace(os.Getenv("LIVENTO_RECEIPT_ISSUER_ADDRESS")),
			TaxCode:      strings.TrimSpace(os.Getenv("LIVENTO_RECEIPT_ISSUER_TAX_CODE")),
		},
		FinanceEmails: mailboxes,
	}
}

// receiptRenderer is the deterministic receipt PDF renderer. None is wired yet: until pkg/receiptpdf lands, the worker
// stays idle and receipts remain pending (Receipts.Ready reports renderer_missing).
func receiptRenderer() usecase.ReceiptRenderer { return nil }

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
