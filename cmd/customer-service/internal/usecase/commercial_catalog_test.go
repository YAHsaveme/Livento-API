package usecase

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
)

func TestEnrichPlanCalculatesPromotionWithoutChangingCheckoutAmount(t *testing.T) {
	plan := enrichPlan(domain.ServicePlan{
		Code:              "month",
		AmountVND:         999_000,
		OriginalAmountVND: 1_470_000,
	})

	if plan.AmountVND != 999_000 {
		t.Fatalf("checkout amount = %d, want 999000", plan.AmountVND)
	}
	if plan.DiscountAmountVND != 471_000 {
		t.Fatalf("discount amount = %d, want 471000", plan.DiscountAmountVND)
	}
	if math.Abs(plan.DiscountPercent-32.040816) > 0.0001 {
		t.Fatalf("discount percent = %f, want about 32.040816", plan.DiscountPercent)
	}
	if plan.Features == nil || plan.BenefitGroups == nil || plan.Entitlements == nil {
		t.Fatal("public catalog collections must serialize as non-null values")
	}
}

func TestCommercialCatalogMigrationSeedsApprovedPlansAndSnapshots(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "migrations", "000024_commercial_plans_entitlements.up.sql")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read commercial catalog migration: %v", err)
	}
	sql := string(content)
	for _, required := range []string{
		"'free', 'Free'",
		"'day', 'Day'",
		"'month', 'Month'",
		"'quarter', 'Quarter'",
		"'year', 'Year'",
		"original_amount_vnd",
		"benefit_groups",
		"entitlements_snapshot",
		"subscription_entitlement_counters",
		"'day', 1",
	} {
		if !strings.Contains(sql, required) {
			t.Errorf("migration is missing %q", required)
		}
	}
}

func TestConsumeEntitlementValidatesTrustedServiceInputBeforeRepository(t *testing.T) {
	usecase := &CustomerUsecase{}
	_, err := usecase.ConsumeEntitlement(t.Context(), ConsumeEntitlementInput{
		TenantID:       "not-a-uuid",
		EntitlementKey: "AI Hosts",
		EventKey:       "short",
		Quantity:       0,
	})
	if err == nil {
		t.Fatal("invalid entitlement consumption input must fail before repository access")
	}
}
