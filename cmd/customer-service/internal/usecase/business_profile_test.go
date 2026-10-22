package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/pkg/admincommand"
	"testing"
)

type profileStoreProbe struct {
	calls int
	err   error
}

func (s *profileStoreProbe) BusinessProfile(context.Context, string) (domain.BusinessProfile, error) {
	return domain.UnknownBusinessProfile(), s.err
}
func (s *profileStoreProbe) ChangeBusinessProfile(context.Context, admincommand.Actor, string, string, domain.BusinessProfileChange) (json.RawMessage, error) {
	s.calls++
	return nil, s.err
}
func TestTask3BusinessProfileUsecaseGuards(t *testing.T) {
	s := &profileStoreProbe{}
	u := NewBusinessProfiles(s)
	zero := int64(0)
	actor := admincommand.Actor{Subject: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Session: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}
	tenant := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	key := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	in := domain.BusinessProfileChange{BusinessProfile: domain.UnknownBusinessProfile(), ExpectedVersion: &zero, Purpose: "classification_review"}
	for _, what := range []string{"invalid_enum", "missing_version", "missing_purpose", "invalid_target", "invalid_actor", "invalid_key"} {
		bad := in
		a := actor
		id, k := tenant, key
		switch what {
		case "invalid_enum":
			bad.AccountKind = "company"
		case "missing_version":
			bad.ExpectedVersion = nil
		case "missing_purpose":
			bad.Purpose = ""
		case "invalid_target":
			id = "name"
		case "invalid_actor":
			a.Subject = ""
		case "invalid_key":
			k = "raw@example.test"
		}
		_, err := u.Change(context.Background(), a, id, k, bad)
		if err == nil || s.calls != 0 {
			t.Fatalf("%s reached storage: calls=%d err=%v", what, s.calls, err)
		}
	}
	s.err = admincommand.ErrConflict
	_, err := u.Change(context.Background(), actor, tenant, key, in)
	if !errors.Is(err, admincommand.ErrConflict) || s.calls != 1 {
		t.Fatal("concurrency conflict lost")
	}
}
