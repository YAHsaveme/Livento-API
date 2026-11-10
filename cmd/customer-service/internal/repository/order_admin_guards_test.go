package repository

import (
	"strings"
	"testing"
)

// Without a database: the used-check must keep covering the minutes lot (usage-service names it "grant:"+grantKey) and the unit lots.
func TestRefundUsedCheckCoversMinutesAndUnitLots(t *testing.T) {
	for _, want := range []string{"unit_wallet_lots", "remaining < granted", "live_credit_lots", "'grant:' || $2", "remaining_ms < granted_ms"} {
		if !strings.Contains(refundUsedSQL, want) {
			t.Fatalf("used check lost %q", want)
		}
	}
}

func TestSettledDetailMarksOnlyTheHeldPayment(t *testing.T) {
	if settledDetail("payos", false) != "payos" || !strings.Contains(settledDetail("payos", true), "held_after_operator_cancel") {
		t.Fatal("detail")
	}
}
