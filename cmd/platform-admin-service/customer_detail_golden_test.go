package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"
)

type detailGoldenRepo struct{ *stubRepository }

func (p *detailGoldenRepo) CustomerDetail(context.Context, string) (AdminCustomerDetail, error) {
	stamp := time.Date(2026, 10, 16, 0, 0, 0, 0, time.UTC)
	name := "Fixture customer"
	customer := AdminCustomer{ID: revealCustomer, Name: &name, Active: true, SignupAt: stamp, EmailConsent: "unknown", PhoneConsent: "unknown", Workspaces: []CustomerWorkspace{{ID: revealCase, Name: "Fixture workspace", Role: "owner", JoinedAt: stamp, Subscriptions: []CustomerSubscription{}, BusinessProfile: unknownBusinessProfile()}}, LastActivity: adminTimestampValue{Availability: "unknown", Reason: "verified_product_activity_unavailable"}, AuthProvider: unavailableField{"unknown", "reviewed non-secret auth provider producer unavailable"}}
	customer.applyContact(revealEmail, nil)
	return AdminCustomerDetail{Customer: customer, Population: "registered_person", AccountStateUpdatedAt: stamp, Payments: CustomerPaymentSummary{Availability: "available", Population: "paying_account_livento_orders_lifetime", PaidRevenue: measured(0)}, Livestreams: []CustomerLiveSummary{{TenantID: revealCase, Availability: "available"}}, Support: CustomerSupportSummary{Availability: "available", Cases: unavailableField{"unknown", "support_case_workflow_not_available"}}}, nil
}
func TestTask3CustomerDetailHTTPGolden(t *testing.T) {
	cfg := testConfig()
	stamp := time.Date(2026, 10, 16, 1, 0, 0, 0, time.UTC)
	h := newHandler(cfg, &detailGoldenRepo{&stubRepository{}}, func() time.Time { return stamp })
	w := request(h, "GET", adminPrefix+"customers/"+revealCustomer, adminToken(t, cfg))
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	assertNoRawContact(t, w.Body.String())
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, w.Body.Bytes(), "", "  "); err != nil {
		t.Fatal(err)
	}
	path := "../../docs/testdata/platform-admin-customer-detail.golden.json"
	if os.Getenv("LIVENTO_TASK3_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, pretty.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
	}
	expected, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("customer detail golden absent: %v", err)
	}
	if !bytes.Equal(bytes.TrimSpace(expected), bytes.TrimSpace(pretty.Bytes())) {
		t.Fatal("customer detail HTTP contract differs from golden")
	}
}
