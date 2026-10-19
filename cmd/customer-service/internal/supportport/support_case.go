// Package supportport defines the support-case persistence boundary shared by
// usecases and repository implementations.
package supportport

import (
	"context"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

type SupportReceipt struct {
	Hash   []byte
	Result domain.SupportCase
}

type SupportTx interface {
	Receipt(context.Context, string, string) (SupportReceipt, error)
	SaveReceipt(context.Context, string, string, string, SupportReceipt) error
	Load(context.Context, string) (domain.SupportCase, error)
	ValidateOrigins(context.Context, domain.SupportCase) error
	Save(context.Context, domain.SupportCase, bool) error
	Append(context.Context, domain.SupportEvent) error
}

type SupportRepository interface {
	WithSupportTx(context.Context, string, string, func(SupportTx) error) error
}
