package accountstate

import (
	"context"
	"encoding/json"
	"github.com/livento/livento/pkg/admincommand"
	"time"
)

type AccountStateChange struct {
	Active            *bool      `json:"active"`
	ExpectedUpdatedAt *time.Time `json:"expected_updated_at"`
	Purpose           string     `json:"purpose"`
}
type AccountStateRepository interface {
	ChangeAccountState(context.Context, admincommand.Actor, string, string, AccountStateChange) (json.RawMessage, error)
}
type AccountState struct{ repo AccountStateRepository }

func NewAccountState(r AccountStateRepository) *AccountState { return &AccountState{r} }
func (u *AccountState) Change(ctx context.Context, a admincommand.Actor, id, key string, in AccountStateChange) (json.RawMessage, error) {
	if !admincommand.ValidID(a.Subject) || !admincommand.ValidID(a.Session) || !admincommand.ValidID(id) || !admincommand.ValidID(key) || in.Active == nil || in.ExpectedUpdatedAt == nil || in.ExpectedUpdatedAt.IsZero() || (in.Purpose != "account_security" && in.Purpose != "customer_request" && in.Purpose != "policy_violation") {
		return nil, admincommand.ErrInvalid
	}
	return u.repo.ChangeAccountState(ctx, a, id, key, in)
}
