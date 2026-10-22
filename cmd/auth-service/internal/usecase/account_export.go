package usecase

import (
	"context"
	"encoding/json"
	"errors"
)

type accountExporter interface {
	ExportAccount(context.Context, string) (json.RawMessage, error)
}

func (u *authUsecase) ExportAccount(ctx context.Context, token string) (json.RawMessage, error) {
	user, err := u.accessUser(ctx, token)
	if err != nil {
		return nil, err
	}
	if user.EmailVerifiedAt == nil || user.LegalVersion != CurrentLegalVersion {
		return nil, ErrLegalConsent
	}
	repo, ok := u.userRepo.(accountExporter)
	if !ok {
		return nil, errors.New("account export unavailable")
	}
	return repo.ExportAccount(ctx, user.ID)
}
