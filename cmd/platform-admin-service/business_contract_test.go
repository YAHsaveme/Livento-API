package main

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func TestBusinessRevenueMeasurements(t *testing.T) {
	out := AdminRevenueResult{Transactions: 10, PaidCount: 2}
	finalizeRevenue(&out, 6000, 1, 2, 3000)
	if out.AOV.Value == nil || *out.AOV.Value != 3000 || out.PaymentSuccessRate.Value == nil || *out.PaymentSuccessRate.Value != 10 || *out.PaymentSuccessRate.Numerator != 1 || *out.PaymentSuccessRate.Denominator != 10 {
		t.Fatalf("different created/paid cohorts must remain distinct: %+v", out)
	}
	if out.FirstTimePayers.Value == nil || *out.FirstTimePayers.Value != 2 || out.PreviousPeriod.DeltaPercent.Value == nil || *out.PreviousPeriod.DeltaPercent.Value != 100 {
		t.Fatalf("payer/delta evidence lost: %+v", out)
	}
	if out.Bucket != "" {
		t.Fatal("measurement calculation must not invent bucket")
	}
}

func TestBusinessObservedAtUsesQueryClock(t *testing.T) {
	now := time.Date(2003, 1, 1, 0, 0, 0, 0, time.UTC)
	out, err := readSignupPayment(context.Background(), nil, businessQuery{Plan: "filtered", ObservedAt: now})
	if err != nil || !out.ObservedAt.Equal(now) {
		t.Fatalf("funnel ignored snapshot clock: %+v %v", out, err)
	}
}

func TestBusinessMeasuredReasonAlwaysSerialized(t *testing.T) {
	raw, err := json.Marshal(measured(1))
	if err != nil || !strings.Contains(string(raw), `"reason":"recorded_source_value"`) {
		t.Fatalf("available measurement lacks required provenance: %s %v", raw, err)
	}
}

func TestBusinessInvalidRateReason(t *testing.T) {
	for _, pair := range [][2]int64{{2, 1}, {-1, 1}, {0, -1}} {
		out := observedRate(pair[0], pair[1], "fixture")
		if out.Value != nil || out.Reason != "invalid_rate_evidence" || out.Numerator != nil || out.Denominator != nil {
			t.Fatalf("invalid evidence mislabeled as empty denominator: %+v", out)
		}
	}
}

func TestBusinessEmptyDenominatorsStayNull(t *testing.T) {
	out := AdminRevenueResult{}
	finalizeRevenue(&out, 0, 0, 0, 0)
	for name, value := range map[string]adminMeasuredValue{"aov": out.AOV, "payment rate": out.PaymentSuccessRate.adminMeasuredValue, "delta": out.PreviousPeriod.DeltaPercent} {
		if value.Availability != "unknown" || value.Value != nil || value.Reason == "" {
			t.Fatalf("%s fabricated zero: %+v", name, value)
		}
	}
	raw, err := json.Marshal(out)
	if err != nil || !strings.Contains(string(raw), `"value":null`) {
		t.Fatalf("null JSON: %s %v", raw, err)
	}
	if out.PaidRevenue.Value == nil || *out.PaidRevenue.Value != 0 {
		t.Fatal("available empty order table still proves gross paid zero")
	}
}

func TestBusinessRevenueNonFiniteFailsClosed(t *testing.T) {
	out := AdminRevenueResult{PaidCount: 1, Transactions: 1}
	finalizeRevenue(&out, math.Inf(1), 1, 1, 1000)
	if out.PaidRevenue.Value != nil || out.AOV.Value != nil || out.PreviousPeriod.DeltaPercent.Value != nil {
		t.Fatal("non-finite evidence serialized as available")
	}
}

func TestBusinessYearBucketAndBounds(t *testing.T) {
	now := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	q := businessQuery{From: now.Add(-366 * 24 * time.Hour), To: now, Bucket: "year", Limit: 25}
	if err := validateBusinessQuery(q); err != nil {
		t.Fatal(err)
	}
	q.From = q.From.Add(-time.Second)
	if validateBusinessQuery(q) == nil {
		t.Fatal("year bucket relaxed time bounds")
	}
}

func TestBusinessPaidEvidenceRequiresOrdering(t *testing.T) {
	if !strings.Contains(paidEvidence, "r.paid_at >= r.created_at") {
		t.Fatal("paid-time revenue accepts impossible paid-before-created orders")
	}
}

func TestBusinessPresentationCatalogGapsAreExplicit(t *testing.T) {
	required := map[string]bool{
		"successful_sessions_count": false, "failed_sessions_count": false,
		"ai_live_hours_per_shop_week": false, "time_to_first_live_ms": false,
		"comment_answer_correctness_rate": false, "shops_live_week4": false,
		"live_retention_week4": false, "trial_to_paid_conversion": false,
		"website_to_signup_conversion": false,
	}
	for _, item := range catalog {
		if _, ok := required[item.id]; ok {
			if item.availability != "unknown" && item.availability != "unsupported" {
				t.Fatalf("unverified presentation metric: %+v", item)
			}
			if item.reason == "" {
				t.Fatal("producer gap missing")
			}
			required[item.id] = true
		}
	}
	for id, present := range required {
		if !present {
			t.Errorf("presentation/marketing gap absent: %s", id)
		}
	}
}
