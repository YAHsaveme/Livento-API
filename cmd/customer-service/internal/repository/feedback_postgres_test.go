package repository_test

import (
	"context"
	"errors"
	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"sync"
	"testing"
)

func TestCustomerFeedbackPostgresRetryRateAndMembership(t *testing.T) {
	f := inboxDB(t)
	ctx := context.Background()
	in := domain.FeedbackInput{Category: "usability", Message: "Góp ý 😊"}
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, _, err := f.repo.SubmitFeedback(ctx, f.tenant, f.user, "retry-key-0001", in)
			if err != nil {
				errs <- err
				return
			}
			ids <- out.ID
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	id := ""
	for got := range ids {
		if id != "" && id != got {
			t.Fatal("retry duplicated")
		}
		id = got
	}
	in.Message = "khác"
	if _, _, err := f.repo.SubmitFeedback(ctx, f.tenant, f.user, "retry-key-0001", in); !errors.Is(err, domain.ErrFeedbackConflict) {
		t.Fatalf("conflict %v", err)
	}
	for i := 0; i < 4; i++ {
		if _, created, err := f.repo.SubmitFeedback(ctx, f.tenant, f.user, "", in); err != nil || !created {
			t.Fatalf("insert %v", err)
		}
	}
	if _, _, err := f.repo.SubmitFeedback(ctx, f.tenant, f.user, "", in); !errors.Is(err, domain.ErrFeedbackRate) {
		t.Fatalf("rate %v", err)
	}
	if _, _, err := f.repo.SubmitFeedback(ctx, f.other, f.user, "", in); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("foreign workspace %v", err)
	}
	f.exec(t, `DELETE FROM tenant_members WHERE tenant_id=$1 AND user_id=$2`, f.tenant, f.user)
	if _, _, err := f.repo.SubmitFeedback(ctx, f.tenant, f.user, "retry-key-0001", in); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("revoked membership %v", err)
	}
}
