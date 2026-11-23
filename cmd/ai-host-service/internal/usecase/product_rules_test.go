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
	// "100%" is an absolute promise: saved only once the owner confirms it.
	var risk *domain.ClaimRiskError
	if _, err := uc.CreateClaim(context.Background(), "t", validUUID, "u", domain.ClaimInput{Text: str("Có đổi trả được không? Được 100%")}); !errors.As(err, &risk) || len(risk.Phrases) != 1 || risk.Phrases[0] != "100%" {
		t.Fatalf("an unconfirmed absolute claim must ask for confirmation: %v", err)
	}
	if _, err := uc.CreateClaim(context.Background(), "t", validUUID, "u", domain.ClaimInput{Text: str("Có đổi trả được không? Được 100%"), ConfirmedRisk: true}); err != nil {
		t.Fatalf("a contradicting pair must save: %v", err)
	}
	_, err := uc.CreateClaim(context.Background(), "t", validUUID, "u", domain.ClaimInput{Text: str("Giảm 100% vì dễ bắt"), ConfirmedRisk: true})
	var refused *domain.ClaimTextError
	if !errors.As(err, &refused) || refused.Message != "Mức giảm phải dưới 100%." || !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestClaimSafetyOnCreateUpdateAndApprove(t *testing.T) {
	repo := &stubProductRepo{}
	uc := NewProductUsecase(repo)
	ctx := context.Background()
	var refused *domain.ClaimTextError
	for _, text := range []string{"Gọi 0912 345 678 để đặt", "Xem tại www.shop.vn", "Hàng đéo tốt", "shit"} {
		if _, err := uc.CreateClaim(ctx, "t", validUUID, "u", domain.ClaimInput{Text: str(text), ConfirmedRisk: true}); !errors.As(err, &refused) {
			t.Errorf("create %q: %v", text, err)
		}
		if _, err := uc.UpdateClaim(ctx, "t", validUUID, validUUID, domain.ClaimInput{Text: str(text), ConfirmedRisk: true}); !errors.As(err, &refused) {
			t.Errorf("update %q: %v", text, err)
		}
		if _, err := uc.UpdateClaim(ctx, "t", validUUID, validUUID, domain.ClaimInput{Status: str("approved"), ExpectedText: str(text), ConfirmedRisk: true}); !errors.As(err, &refused) {
			t.Errorf("approve %q: %v", text, err)
		}
	}
	var risk *domain.ClaimRiskError
	if _, err := uc.UpdateClaim(ctx, "t", validUUID, validUUID, domain.ClaimInput{Status: str("approved"), ExpectedText: str("Trị dứt mụn")}); !errors.As(err, &risk) {
		t.Errorf("approving a health claim needs confirmation: %v", err)
	}
	if _, err := uc.UpdateClaim(ctx, "t", validUUID, validUUID, domain.ClaimInput{Status: str("approved"), ExpectedText: str("Trị dứt mụn"), ConfirmedRisk: true}); err != nil {
		t.Errorf("confirmed approval: %v", err)
	}
	if _, err := uc.UpdateClaim(ctx, "t", validUUID, validUUID, domain.ClaimInput{Status: str("rejected")}); err != nil {
		t.Errorf("rejecting is never checked: %v", err)
	}
	claim, err := uc.CreateClaim(ctx, "t", validUUID, "u", domain.ClaimInput{Text: str("<b>Vải</b>   cotton 😍\nthoáng mát")})
	if err != nil || claim.Text != "Vải cotton thoáng mát" {
		t.Errorf("cleaned text = %+v %v", claim, err)
	}

	legacy := "Vải  <b>cotton</b> 😍"
	if _, err := uc.UpdateClaim(ctx, "t", validUUID, validUUID, domain.ClaimInput{Status: str("approved"), ExpectedText: &legacy}); err != nil {
		t.Fatal(err)
	}
	if in := repo.claimIn; in.ApprovedText == nil || *in.ApprovedText != "Vải cotton" || *in.ExpectedText != legacy {
		t.Fatalf("approval must compare the original and store the cleaned wording: %+v", in)
	}
	if _, err := uc.UpdateClaim(ctx, "t", validUUID, validUUID, domain.ClaimInput{Status: str("approved"), ExpectedText: str("Xem ht<b>tps</b>://shop.example")}); !errors.As(err, &refused) {
		t.Fatalf("approval allowed a link split by markup: %v", err)
	}
}
