package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
)

const (
	noReturn  = "Mua rồi miễn đổi trả"
	yesReturn = "Có đổi trả được không? Được 100%"
)

func live(id, text string) domain.Claim {
	return domain.Claim{ID: id, Text: text, Status: domain.ClaimStatusApproved}
}

func TestCheckClaimRulesRefusesAPromiseThatContradictsABlanketDenial(t *testing.T) {
	err := checkClaimRules(yesReturn, "", []domain.Claim{live("1", noReturn)})
	if !errors.Is(err, domain.ErrProductInvalid) || !strings.Contains(err.Error(), noReturn) || !strings.Contains(err.Error(), yesReturn) {
		t.Fatalf("the error names both lines: %v", err)
	}
}

func TestCheckClaimRulesRefusesTheDenialToo(t *testing.T) {
	if err := checkClaimRules(noReturn, "", []domain.Claim{live("1", yesReturn)}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("order must not matter: %v", err)
	}
}

func TestCheckClaimRulesRefusesNoWarrantyAgainstAWarrantyPromise(t *testing.T) {
	if err := checkClaimRules("Không bảo hành", "", []domain.Claim{live("1", "Bảo hành 12 tháng")}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestCheckClaimRulesKeepsLegalCombinations(t *testing.T) {
	cases := map[string][2]string{
		"scoped denial":           {"Không bảo hành khi rơi vỡ", "Bảo hành 12 tháng"},
		"denial after a period":   {"Không đổi trả sau 7 ngày", "Đổi trả trong 7 ngày"},
		"free returns":            {"Miễn phí đổi trả", "Có đổi trả được không? Được trong 7 ngày"},
		"return vs warranty":      {"Không đổi trả", "Bảo hành 12 tháng"},
		"unrelated":               {"Giao hàng ngay trong ngày", noReturn},
		"unanswered faq":          {"Có đổi trả được không?", noReturn},
		"faq denial, same denial": {"Có đổi trả được không? Không", noReturn},
	}
	for name, c := range cases {
		if err := checkClaimRules(c[0], "", []domain.Claim{live("1", c[1])}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckClaimRulesIgnoresArchivedRejectedAndItself(t *testing.T) {
	siblings := []domain.Claim{
		{ID: "1", Text: noReturn, Status: domain.ClaimStatusArchived},
		{ID: "2", Text: noReturn, Status: domain.ClaimStatusRejected},
		live("3", yesReturn),
	}
	if err := checkClaimRules(yesReturn, "3", siblings); err != nil {
		t.Fatalf("got %v", err)
	}
}

func TestCheckClaimRulesRefusesAFreeProductDiscount(t *testing.T) {
	if err := checkClaimRules("Giảm 100% vì dễ bắt", "", nil); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestCheckClaimRulesKeepsRealDiscounts(t *testing.T) {
	for _, text := range []string{"Giảm 100% phí vận chuyển cho đơn từ 300k", "Giảm 20% cho đơn đầu tiên", "Giảm giá 50%"} {
		if err := checkClaimRules(text, "", nil); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestCreateClaimRefusesAContradictionWithAnExistingClaim(t *testing.T) {
	repo := &stubProductRepo{product: &domain.Product{Claims: []domain.Claim{live("1", noReturn)}}}
	_, err := NewProductUsecase(repo).CreateClaim(context.Background(), "t", validUUID, "u", domain.ClaimInput{Text: str(yesReturn)})
	if !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestUpdateClaimRefusesApprovingAContradictingDraft(t *testing.T) {
	draft := domain.Claim{ID: validUUID, Text: yesReturn, Status: domain.ClaimStatusDraft}
	repo := &stubProductRepo{product: &domain.Product{Claims: []domain.Claim{live("1", noReturn), draft}}}
	_, err := NewProductUsecase(repo).UpdateClaim(context.Background(), "t", validUUID, validUUID, domain.ClaimInput{Status: str(domain.ClaimStatusApproved), ExpectedText: str(yesReturn)})
	if !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("got %v", err)
	}
}

func TestUpdateClaimAllowsArchivingTheConflictingLine(t *testing.T) {
	line := domain.Claim{ID: validUUID, Text: yesReturn, Status: domain.ClaimStatusApproved}
	repo := &stubProductRepo{product: &domain.Product{Claims: []domain.Claim{live("1", noReturn), line}}}
	if _, err := NewProductUsecase(repo).UpdateClaim(context.Background(), "t", validUUID, validUUID, domain.ClaimInput{Status: str(domain.ClaimStatusArchived)}); err != nil {
		t.Fatalf("archiving is how the owner resolves a conflict: %v", err)
	}
}
