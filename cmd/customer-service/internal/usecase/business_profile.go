package usecase

import (
	"context"
	"encoding/json"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/admincommand"
	"time"
)

type BusinessProfileRepository interface {
	BusinessProfile(context.Context, string) (domain.BusinessProfile, error)
	ChangeBusinessProfile(context.Context, admincommand.Actor, string, string, domain.BusinessProfileChange) (json.RawMessage, error)
}
type BusinessProfiles struct{ repo BusinessProfileRepository }

func (u *CustomerUsecase) BusinessProfiles() *BusinessProfiles {
	r, ok := u.repository.(BusinessProfileRepository)
	if !ok {
		return nil
	}
	return NewBusinessProfiles(r)
}
func (u *CustomerUsecase) BusinessProfileSessionCheck() admincommand.SessionCheck {
	r, ok := u.repository.(interface {
		AdminSession(context.Context, string, string, time.Time) (bool, error)
	})
	if !ok {
		return nil
	}
	return r.AdminSession
}
func NewBusinessProfiles(r BusinessProfileRepository) *BusinessProfiles { return &BusinessProfiles{r} }
func (u *BusinessProfiles) Get(ctx context.Context, id string) (domain.BusinessProfile, error) {
	if !admincommand.ValidID(id) {
		return domain.BusinessProfile{}, admincommand.ErrInvalid
	}
	return u.repo.BusinessProfile(ctx, id)
}
func (u *BusinessProfiles) Change(ctx context.Context, a admincommand.Actor, id, key string, in domain.BusinessProfileChange) (json.RawMessage, error) {
	if !admincommand.ValidID(a.Subject) || !admincommand.ValidID(a.Session) || !admincommand.ValidID(id) || !admincommand.ValidID(key) || in.Validate() != nil {
		return nil, admincommand.ErrInvalid
	}
	return u.repo.ChangeBusinessProfile(ctx, a, id, key, in)
}
