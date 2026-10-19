package accountstate

import (
	"context"
	"encoding/json"
	"github.com/livento/livento/pkg/admincommand"
	"testing"
	"time"
)

type stateProbe struct{ calls int }

func (s *stateProbe) ChangeAccountState(context.Context, admincommand.Actor, string, string, AccountStateChange) (json.RawMessage, error) {
	s.calls++
	return nil, nil
}
func TestTask3AccountStateUsecaseGuards(t *testing.T) {
	s := &stateProbe{}
	u := NewAccountState(s)
	active := false
	now := time.Now()
	in := AccountStateChange{Active: &active, ExpectedUpdatedAt: &now, Purpose: "account_security"}
	a := admincommand.Actor{Subject: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Session: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}
	id := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	key := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	for _, f := range []string{"active", "precondition", "purpose", "target", "key", "actor"} {
		bad := in
		actor := a
		target, k := id, key
		switch f {
		case "active":
			bad.Active = nil
		case "precondition":
			bad.ExpectedUpdatedAt = nil
		case "purpose":
			bad.Purpose = "paste password"
		case "target":
			target = "raw@example.test"
		case "key":
			k = ""
		case "actor":
			actor.Subject = ""
		}
		if _, err := u.Change(context.Background(), actor, target, k, bad); err == nil || s.calls != 0 {
			t.Fatalf("unsafe account change %s reached owner repository", f)
		}
	}
	if _, err := u.Change(context.Background(), a, id, key, in); err != nil || s.calls != 1 {
		t.Fatal("valid suspend not delegated")
	}
	active = true
	if _, err := u.Change(context.Background(), a, id, key, in); err != nil || s.calls != 2 {
		t.Fatal("valid reactivation not delegated")
	}
}
