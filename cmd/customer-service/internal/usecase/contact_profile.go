package usecase

import (
	"context"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"regexp"
	"strings"
)

var vnPhone = regexp.MustCompile(`^\+84[35789][0-9]{8}$`)

func normalizePhone(phone *string) (*string, error) {
	if phone == nil || strings.TrimSpace(*phone) == "" {
		return nil, nil
	}
	p := strings.NewReplacer(" ", "", "-", "", ".", "", "(", "", ")", "").Replace(strings.TrimSpace(*phone))
	if strings.HasPrefix(p, "0") {
		p = "+84" + p[1:]
	}
	if !vnPhone.MatchString(p) {
		return nil, domain.ErrInvalidInput
	}
	return &p, nil
}
func validConsent(s string) bool { return s == "unknown" || s == "opted_in" || s == "opted_out" }
func (u *CustomerUsecase) ContactProfile(ctx context.Context, user string, in *domain.ContactInput) (*domain.ContactProfile, error) {
	if !validUUIDs(user) {
		return nil, domain.ErrInvalidInput
	}
	if in != nil {
		if !validConsent(in.EmailConsent) || !validConsent(in.PhoneConsent) {
			return nil, domain.ErrInvalidInput
		}
		var err error
		in.Phone, err = normalizePhone(in.Phone)
		if err != nil {
			return nil, err
		}
	}
	repo, ok := u.repository.(domain.ContactRepository)
	if !ok {
		return nil, domain.ErrNotFound
	}
	return repo.ContactProfile(ctx, user, in)
}
