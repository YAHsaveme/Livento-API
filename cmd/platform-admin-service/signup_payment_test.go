package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestSignupPaymentMatureCohort(t *testing.T) {
	p50 := 3600.0
	out := signupPaymentMeasurements(10, 4, 3, &p50)
	if out.OverallConversion.Value == nil || *out.OverallConversion.Value != 40 || *out.OverallConversion.Numerator != 4 || *out.OverallConversion.Denominator != 10 {
		t.Fatalf("cohort rate: %+v", out)
	}
	if len(out.Steps) != 2 || out.Steps[0].ID != "signup" || out.Steps[1].ID != "first_paid" || out.Steps[1].Count != 4 {
		t.Fatalf("stable steps: %+v", out)
	}
	if out.DropOffCount.Value == nil || *out.DropOffCount.Value != 6 || out.DropOffRate.Value == nil || *out.DropOffRate.Value != 60 || out.LargestDropOff == nil || out.LargestDropOff.ToStep != "first_paid" {
		t.Fatalf("drop-off: %+v", out)
	}
	if out.MaturingSignups.Value == nil || *out.MaturingSignups.Value != 3 || out.P50Seconds.Value == nil || *out.P50Seconds.Value != p50 {
		t.Fatalf("followup/time evidence: %+v", out)
	}
}

type funnelRowsTx struct {
	pgx.Tx
	values [][]any
}

func (tx *funnelRowsTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &directoryRows{values: tx.values}, nil
}

func TestSignupPaymentTotalRowOrderIndependent(t *testing.T) {
	at := time.Date(2003, 1, 1, 0, 0, 0, 0, time.UTC)
	tx := &funnelRowsTx{values: [][]any{
		{&at, int64(2), int64(1), int64(0), (*float64)(nil)},
		{(*time.Time)(nil), int64(2), int64(1), int64(0), (*float64)(nil)},
	}}
	out, err := readSignupPayment(context.Background(), tx, businessQuery{From: at, To: at.Add(60 * 24 * time.Hour), Bucket: "day"})
	if err != nil || len(out.Series) != 1 || out.OverallConversion.Value == nil || *out.OverallConversion.Value != 50 {
		t.Fatalf("total row discarded earlier bucket: %+v %v", out, err)
	}
}

func TestSignupPaymentInvalidTotalWithholdsBucketRates(t *testing.T) {
	at := time.Date(2003, 1, 1, 0, 0, 0, 0, time.UTC)
	tx := &funnelRowsTx{values: [][]any{
		{(*time.Time)(nil), int64(1), int64(2), int64(0), (*float64)(nil)},
		{&at, int64(2), int64(1), int64(0), (*float64)(nil)},
	}}
	out, err := readSignupPayment(context.Background(), tx, businessQuery{From: at, To: at.Add(60 * 24 * time.Hour), Bucket: "day"})
	if err != nil || out.Availability != "unknown" || len(out.Series) != 0 {
		t.Fatalf("invalid total published numeric bucket evidence: %+v %v", out, err)
	}
}

func TestSignupPaymentUnsupportedFiltersKeepCountEvidenceNull(t *testing.T) {
	out, err := readSignupPayment(context.Background(), nil, businessQuery{Plan: "unsupported-plan"})
	if err != nil || out.Availability != "unsupported" || out.OverallConversion.Value != nil || out.OverallConversion.Numerator != nil || out.OverallConversion.Denominator != nil || out.DropOffCount.Value != nil || len(out.Steps) != 0 || len(out.Series) != 0 {
		t.Fatalf("unsupported funnel invented counts: %+v %v", out, err)
	}
}

func TestSignupPaymentEmptyCohortHasNoRateOrMedian(t *testing.T) {
	out := signupPaymentMeasurements(0, 0, 5, nil)
	if out.OverallConversion.Value != nil || out.DropOffRate.Value != nil || out.P50Seconds.Value != nil || out.LargestDropOff != nil {
		t.Fatalf("empty followup invented measurement: %+v", out)
	}
	if out.MaturingSignups.Value == nil || *out.MaturingSignups.Value != 5 {
		t.Fatal("maturing signups silently dropped")
	}
	raw, err := json.Marshal(out)
	if err != nil || !strings.Contains(string(raw), `"value":null`) {
		t.Fatalf("null serialized: %s %v", raw, err)
	}
}

func TestSignupPaymentInvalidEvidenceFailsClosed(t *testing.T) {
	badTime := -1.0
	for _, out := range []AdminSignupPaymentFunnel{signupPaymentMeasurements(1, 2, 0, nil), signupPaymentMeasurements(2, 1, 0, &badTime)} {
		if out.Availability != "unknown" || out.OverallConversion.Value != nil || out.P50Seconds.Value != nil {
			t.Fatalf("bad attribution accepted: %+v", out)
		}
	}
}
