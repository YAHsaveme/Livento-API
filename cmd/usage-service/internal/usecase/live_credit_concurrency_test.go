package usecase_test

import (
	"context"
	"sync"
	"testing"
)

func TestConcurrentSettlementAndIntakeNeverDoubleCharge(t *testing.T) {
	e := newLCEnv(t, nil)
	s := e.seedSession()
	id := s.LiveCreditIdentity
	e.grant(s.TenantID, 1_000_000, "g")
	e.mediaFor(s, 10, "me-1")
	e.emit(id, e.phase("warming", 1, 0), "processed", true)
	e.emit(id, e.broadcast(2, 10, "me-1"), "processed", true)
	e.emit(id, e.terminal(3, 110, "normal_end"), "processed", true)
	e.setNow(500)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var err error
			if i%2 == 0 {
				_, err = e.intake.RunOnce(context.Background()) // two workers racing over the same rows
			} else {
				_, err = e.settlement.Settle(context.Background(), id)
			}
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	e.pass()
	if got := net(e.ledger(id)); got != ms(100) {
		t.Fatalf("racing workers must charge exactly once: %d (%+v)", got, e.ledger(id))
	}
	if n := e.count(`SELECT count(*) FROM live_credit_evidence_intake WHERE tenant_id = $1 AND status = 'accepted'`, s.TenantID); n != 3 {
		t.Fatalf("each webhook row is recorded exactly once: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM live_credit_ledger_entries WHERE tenant_id = $1 AND entry_kind = 'usage'`, s.TenantID); n != 1 {
		t.Fatalf("one usage entry expected, got %d", n)
	}
}
