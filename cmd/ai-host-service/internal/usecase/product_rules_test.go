package usecase

import (
	"context"
	"errors"
	"testing"

	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
)

func TestCheckClaimRulesAllowsContradictingReturnClaims(t *testing.T) {
	// The pair is only checked one at a time now; neither line alone is refused.
	for _, text := range []string{"Mua rồi miễn đổi trả", "Có đổi trả được không? Được 100%", "Không bảo hành"} {
		if err := checkClaimRules(text); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestCheckClaimRulesRefusesAFreeProductDiscount(t *testing.T) {
	if err := checkClaimRules("Giảm 100% vì dễ bắt"); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestCheckClaimRulesKeepsRealDiscounts(t *testing.T) {
	for _, text := range []string{"Giảm 100% phí vận chuyển cho đơn từ 300k", "Giảm 20% cho đơn đầu tiên", "Giảm giá 50%"} {
		if err := checkClaimRules(text); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestCreateClaimSavesAContradictingPairButRefusesAFreeDiscount(t *testing.T) {
	repo := &stubProductRepo{product: &domain.Product{Claims: []domain.Claim{{ID: "1", Text: "Mua rồi miễn đổi trả", Status: domain.ClaimStatusApproved}}}}
	uc := NewProductUsecase(repo)
	if _, err := uc.CreateClaim(context.Background(), "t", validUUID, "u", domain.ClaimInput{Text: str("Có đổi trả được không? Được 100%")}); err != nil {
		t.Fatalf("a contradicting pair must save: %v", err)
	}
	_, err := uc.CreateClaim(context.Background(), "t", validUUID, "u", domain.ClaimInput{Text: str("Giảm 100% vì dễ bắt")})
	if !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("got %v", err)
	}
}
