package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// BYOK is paid-only: unpaid, lapsed and unknown (no checker / lookup error) all fail closed on every write and on session start,
// while list and delete keep working so a lapsed workspace can still remove its keys.
func TestBYOKPaidGate(t *testing.T) {
	ctx := context.Background()
	face := "6ebf0aa7-6fed-443d-a4c6-fd1e8d6a8ed5"
	svc, _, _ := newByokService(t, nil)
	plans := svc.opts.Plans.(*fakePlans)
	c := createSimli(t, svc, byokTenantA) // paid at this point
	if o, err := svc.Overview(ctx, byokTenantA); err != nil || !o.ByokAllowed {
		t.Fatalf("paid overview: %+v %v", o, err)
	}
	if err := svc.Verify(ctx, byokTenantA, c.ID); err != nil {
		t.Fatalf("paid verify: %v", err)
	}

	cases := map[string]struct {
		set  func()
		want error
	}{
		"unpaid or lapsed": {func() { plans.paid, plans.err = false, nil }, domain.ErrAvatarPlanRequired},
		"lookup error":     {func() { plans.paid, plans.err = true, errors.New("db down secret-detail") }, domain.ErrBYOKProviderUnavailable},
		"no checker":       {func() { svc.opts.Plans = nil }, domain.ErrAvatarPlanRequired},
	}
	for name, tc := range cases {
		svc.opts.Plans = plans
		tc.set()
		in := CreateAvatarConnectionInput{Provider: "simli", Label: "x", APIKey: byokSecret, AcceptTerms: true}
		if _, err := svc.Create(ctx, byokTenantA, "u", in); !errors.Is(err, tc.want) {
			t.Fatalf("%s create: %v", name, err)
		}
		if _, err := svc.Check(ctx, byokTenantA, "u", c.ID, ""); !errors.Is(err, tc.want) {
			t.Fatalf("%s check: %v", name, err)
		}
		if _, err := svc.CreateAvatar(ctx, byokTenantA, "u", ByokAvatarInput{ConnectionID: c.ID, AvatarID: face, DisplayName: "A"}); !errors.Is(err, tc.want) {
			t.Fatalf("%s create avatar: %v", name, err)
		}
		if _, err := svc.UpdateAvatar(ctx, byokTenantA, "u", byokTenantB, ByokAvatarPatchInput{}); !errors.Is(err, tc.want) {
			t.Fatalf("%s update avatar: %v", name, err)
		}
		if err := svc.Verify(ctx, byokTenantA, c.ID); !errors.Is(err, tc.want) {
			t.Fatalf("%s verify: %v", name, err)
		}
		if _, err := svc.SealForSession(ctx, byokTenantA, "s", c.ID, "simli"); !errors.Is(err, tc.want) {
			t.Fatalf("%s seal: %v", name, err)
		}
		o, err := svc.Overview(ctx, byokTenantA)
		if err != nil || o.ByokAllowed || len(o.Connections) != 1 {
			t.Fatalf("%s overview must list but not allow: %+v %v", name, o, err)
		}
		if _, err := svc.ListAvatars(ctx, byokTenantA); err != nil {
			t.Fatalf("%s list avatars: %v", name, err)
		}
	}
	svc.opts.Plans = plans
	plans.paid, plans.err = false, nil
	if res, err := svc.Delete(ctx, byokTenantA, "u", c.ID); err != nil || !res.Deleted {
		t.Fatalf("a lapsed workspace must still delete its key: %+v %v", res, err)
	}
}
