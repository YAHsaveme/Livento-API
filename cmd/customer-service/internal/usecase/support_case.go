package usecase

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/admincommand"
	"time"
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
type SupportCases struct {
	repo SupportRepository
	now  func() time.Time
}

func NewSupportCases(r SupportRepository, now func() time.Time) *SupportCases {
	return &SupportCases{r, now}
}
func (u *CustomerUsecase) SupportCases() *SupportCases {
	r, ok := u.repository.(SupportRepository)
	if !ok {
		return nil
	}
	return NewSupportCases(r, time.Now)
}
func (u *SupportCases) Command(ctx context.Context, a admincommand.Actor, id, key string, in domain.SupportCommand) (domain.SupportCase, error) {
	var out domain.SupportCase
	if !admincommand.ValidID(a.Subject) || !admincommand.ValidID(a.Session) || !admincommand.ValidID(id) || !admincommand.ValidID(key) || in.Validate() != nil {
		return out, admincommand.ErrInvalid
	}
	raw, _ := json.Marshal(struct {
		ID    string
		Input domain.SupportCommand
	}{id, in})
	hash := sha256.Sum256(raw)
	err := u.repo.WithSupportTx(ctx, a.Subject, key, func(tx SupportTx) error {
		receipt, e := tx.Receipt(ctx, a.Subject, key)
		if e == nil {
			if !bytes.Equal(receipt.Hash, hash[:]) {
				return admincommand.ErrConflict
			}
			out = receipt.Result
			return nil
		}
		if !errors.Is(e, admincommand.ErrNotFound) {
			return e
		}
		now := u.now().UTC()
		if in.Action == "create" {
			out, e = domain.NewSupportCase(id, in, now)
		} else {
			out, e = tx.Load(ctx, id)
			if e == nil {
				out, e = out.Apply(in, now)
			}
		}
		if e != nil {
			return e
		}
		if in.Action == "create" || in.Action == "link" {
			if e = tx.ValidateOrigins(ctx, out); e != nil {
				return e
			}
		}
		if e = tx.Save(ctx, out, in.Action == "create"); e != nil {
			return e
		}
		event := domain.SupportEvent{CaseID: out.ID, Version: out.Version, Kind: in.Action, OperatorSubject: a.Subject, SessionJTI: a.Session, Status: out.Status, Priority: out.Priority, Assignee: out.Assignee, ResolutionCode: out.ResolutionCode, CreatedAt: now}
		if e = tx.Append(ctx, event); e != nil {
			return e
		}
		return tx.SaveReceipt(ctx, a.Subject, a.Session, key, SupportReceipt{Hash: hash[:], Result: out})
	})
	return out, err
}
