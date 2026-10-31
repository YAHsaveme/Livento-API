package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
)

type stubProductRepo struct {
	domain.ProductRepository
	created  *domain.ProductInput
	updated  *domain.ProductInput
	claimIn  *domain.ClaimInput
	sessions []string
	stored   domain.Product
}

func (s *stubProductRepo) GetProduct(_ context.Context, _, _ string) (*domain.Product, error) {
	p := s.stored
	return &p, nil
}

func (s *stubProductRepo) CreateProduct(_ context.Context, _, _ string, in domain.ProductInput) (*domain.Product, error) {
	s.created = &in
	return &domain.Product{ID: "p"}, nil
}
func (s *stubProductRepo) UpdateProduct(_ context.Context, _, _ string, in domain.ProductInput) (*domain.Product, error) {
	s.updated = &in
	return &domain.Product{ID: "p"}, nil
}
func (s *stubProductRepo) CreateClaim(_ context.Context, _, _, _, claimType, text string) (*domain.Claim, error) {
	return &domain.Claim{Type: claimType, Text: text, Status: domain.ClaimStatusDraft}, nil
}
func (s *stubProductRepo) UpdateClaim(_ context.Context, _, _, _ string, in domain.ClaimInput) (*domain.Claim, error) {
	s.claimIn = &in
	return &domain.Claim{}, nil
}
func (s *stubProductRepo) SetSessionProducts(_ context.Context, _, _ string, ids []string) (*domain.SessionProducts, error) {
	s.sessions = ids
	return &domain.SessionProducts{ProductIDs: ids}, nil
}

func str(v string) *string { return &v }
func i64(v int64) *int64   { return &v }
func num(v int) *int       { return &v }

const validUUID = "11111111-1111-4111-8111-111111111111"

func TestCreateProductValidation(t *testing.T) {
	good := domain.ProductInput{Name: str("  Áo thun  "), PriceVND: i64(189000), Stock: num(5)}
	repo := &stubProductRepo{}
	u := NewProductUsecase(repo)
	if _, err := u.CreateProduct(context.Background(), "t", "u", good); err != nil {
		t.Fatal(err)
	}
	if *repo.created.Name != "Áo thun" || *repo.created.Status != domain.ProductStatusActive {
		t.Fatalf("name is trimmed and status defaults to active: %+v", repo.created)
	}
	bad := map[string]domain.ProductInput{
		"no name":        {PriceVND: i64(1), Stock: num(0)},
		"short name":     {Name: str("A"), PriceVND: i64(1)},
		"no price":       {Name: str("Áo thun")},
		"negative price": {Name: str("Áo thun"), PriceVND: i64(-1)},
		"huge price":     {Name: str("Áo thun"), PriceVND: i64(maxPriceVND + 1)},
		"negative stock": {Name: str("Áo thun"), PriceVND: i64(1), Stock: num(-1)},
		"bad status":     {Name: str("Áo thun"), PriceVND: i64(1), Status: str("deleted")},
		"nul byte":       {Name: str("Áo\x00thun"), PriceVND: i64(1)},
		"long text":      {Name: str("Áo thun"), PriceVND: i64(1), Description: str(strings.Repeat("a", 4001))},
	}
	for name, in := range bad {
		if _, err := u.CreateProduct(context.Background(), "t", "u", in); !errors.Is(err, domain.ErrProductInvalid) {
			t.Errorf("%s: got %v, want ErrProductInvalid", name, err)
		}
	}
}

func TestUpdateKeepsUnsentFieldsAndRejectsBadID(t *testing.T) {
	repo := &stubProductRepo{}
	u := NewProductUsecase(repo)
	if _, err := u.UpdateProduct(context.Background(), "t", "not-a-uuid", domain.ProductInput{Name: str("x y")}); !errors.Is(err, domain.ErrProductNotFound) {
		t.Fatalf("bad id: %v", err)
	}
	if _, err := u.UpdateProduct(context.Background(), "t", validUUID, domain.ProductInput{PriceVND: i64(5000)}); err != nil {
		t.Fatal(err)
	}
	if repo.updated.Name != nil || repo.updated.Stock != nil || *repo.updated.PriceVND != 5000 {
		t.Fatalf("only the price should change: %+v", repo.updated)
	}
	if _, err := u.ArchiveProduct(context.Background(), "t", validUUID); err != nil || *repo.updated.Status != domain.ProductStatusArchived {
		t.Fatalf("archive: %v %+v", err, repo.updated)
	}
}

func TestClaimRules(t *testing.T) {
	repo := &stubProductRepo{}
	u := NewProductUsecase(repo)
	claim, err := u.CreateClaim(context.Background(), "t", validUUID, "u", domain.ClaimInput{Text: str("Vải cotton, có size S, M, L.")})
	if err != nil || claim.Status != domain.ClaimStatusDraft || claim.Type != "feature" {
		t.Fatalf("a new claim is a draft feature: %+v %v", claim, err)
	}
	// Even if the client asks for approved, a created claim is a draft.
	claim, _ = u.CreateClaim(context.Background(), "t", validUUID, "u", domain.ClaimInput{Text: str("Bảo hành 3 tháng."), Status: str("approved")})
	if claim.Status != domain.ClaimStatusDraft {
		t.Fatalf("creation must not approve: %+v", claim)
	}
	for name, in := range map[string]domain.ClaimInput{
		"no text":   {},
		"too short": {Text: str("abc")},
		"bad type":  {Text: str("Một sự thật hợp lệ"), Type: str("guarantee")},
		"nul":       {Text: str("Một sự\x00thật")},
		"too long":  {Text: str(strings.Repeat("a", 501))},
	} {
		if _, err := u.CreateClaim(context.Background(), "t", validUUID, "u", in); !errors.Is(err, domain.ErrProductInvalid) {
			t.Errorf("create %s: got %v", name, err)
		}
	}
	if _, err := u.UpdateClaim(context.Background(), "t", validUUID, validUUID, domain.ClaimInput{}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Errorf("empty update: %v", err)
	}
	if _, err := u.UpdateClaim(context.Background(), "t", validUUID, validUUID, domain.ClaimInput{Status: str("published")}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Errorf("unknown status: %v", err)
	}
	if _, err := u.UpdateClaim(context.Background(), "t", validUUID, validUUID, domain.ClaimInput{Status: str("approved")}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Errorf("approving without the wording that was read must be refused: %v", err)
	}
	if _, err := u.UpdateClaim(context.Background(), "t", validUUID, validUUID, domain.ClaimInput{Status: str("approved"), ExpectedText: str("  Bảo hành 3 tháng.  ")}); err != nil || *repo.claimIn.Status != "approved" || *repo.claimIn.ExpectedText != "Bảo hành 3 tháng." {
		t.Errorf("approve with the expected wording: %v %+v", err, repo.claimIn)
	}
	if _, err := u.UpdateClaim(context.Background(), "t", validUUID, validUUID, domain.ClaimInput{Status: str("rejected")}); err != nil {
		t.Errorf("rejecting needs no expected wording: %v", err)
	}
	if _, err := u.UpdateClaim(context.Background(), "t", "x", validUUID, domain.ClaimInput{Status: str("rejected")}); !errors.Is(err, domain.ErrClaimNotFound) {
		t.Errorf("bad product id: %v", err)
	}
}

func TestSessionProductsAreDeduplicatedAndBounded(t *testing.T) {
	repo := &stubProductRepo{}
	u := NewProductUsecase(repo)
	other := "22222222-2222-4222-8222-222222222222"
	if _, err := u.SetSessionProducts(context.Background(), "t", validUUID, []string{validUUID, strings.ToUpper(validUUID), other}); err != nil {
		t.Fatal(err)
	}
	if len(repo.sessions) != 2 || repo.sessions[0] != validUUID || repo.sessions[1] != other {
		t.Fatalf("duplicates dropped, order kept: %v", repo.sessions)
	}
	if _, err := u.SetSessionProducts(context.Background(), "t", validUUID, []string{"nope"}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("bad product id: %v", err)
	}
	if _, err := u.SetSessionProducts(context.Background(), "t", "nope", nil); !errors.Is(err, domain.ErrSessionNotFound) {
		t.Fatalf("bad session id: %v", err)
	}
	many := make([]string, maxSessionProduct+1)
	for i := range many {
		many[i] = "33333333-3333-4333-8333-" + strings.Repeat("0", 8) + string(rune('a'+i%6)) + string(rune('a'+(i/6)%6)) + "00"
	}
	if _, err := u.SetSessionProducts(context.Background(), "t", validUUID, many); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("too many: %v", err)
	}
}

// Vietnamese can be typed or pasted in composed (NFC) or decomposed (NFD) form. Both must be stored and
// compared as the same wording, otherwise an approval of text that looks identical is refused.
func TestVietnameseWordingIsNormalised(t *testing.T) {
	composed := "Áo thun cổ tròn"
	decomposed := "A\u0301o thun co\u0302\u0309 tro\u0300n"
	repo := &stubProductRepo{}
	u := NewProductUsecase(repo)
	if _, err := u.CreateProduct(context.Background(), "t", "u", domain.ProductInput{Name: str(decomposed), PriceVND: i64(1)}); err != nil {
		t.Fatal(err)
	}
	if *repo.created.Name != composed {
		t.Fatalf("name stored as %q, want the composed form", *repo.created.Name)
	}
	if _, err := u.UpdateClaim(context.Background(), "t", validUUID, validUUID, domain.ClaimInput{Status: str("approved"), ExpectedText: str(decomposed)}); err != nil {
		t.Fatal(err)
	}
	if *repo.claimIn.ExpectedText != composed {
		t.Fatalf("expected text compared as %q, want the composed form", *repo.claimIn.ExpectedText)
	}
}

func TestNormalizePronunciation(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"Lai-ven-to", "Lai-ven-to", true},
		{"Lai - ven   to", "Lai-ven to", true},
		{"Lai--ven", "Lai-ven", true},
		{"-Lai-ven-", "Lai-ven", true},
		{"Lơ-rê-an", "Lơ-rê-an", true},
		{"", "", true},
		{strings.Repeat("a", 120), strings.Repeat("a", 120), true},
		{"một hai ba bốn năm sáu bảy tám", "một hai ba bốn năm sáu bảy tám", true},
		{"Lai-ven-to 2", "", false},
		{"Lai.ven", "", false},
		{"Lai_ven", "", false},
		{"L", "", false},
		{strings.Repeat("a", 121), "", false},
		{"một hai ba bốn năm sáu bảy tám chín", "", false},
	}
	for _, c := range cases {
		got, err := normalizePronunciation(c.in)
		if c.ok && (err != nil || got != c.want) {
			t.Errorf("%q: got %q %v, want %q", c.in, got, err, c.want)
		}
		if !c.ok && !errors.Is(err, domain.ErrProductInvalid) {
			t.Errorf("%q: got %q %v, want ErrProductInvalid", c.in, got, err)
		}
	}
}

func TestCreateProductBrandPronunciation(t *testing.T) {
	repo := &stubProductRepo{}
	u := NewProductUsecase(repo)
	in := domain.ProductInput{Name: str("Áo thun"), PriceVND: i64(1), Brand: str("Livento"), BrandPronunciation: str(" Lai -  ven-to ")}
	if _, err := u.CreateProduct(context.Background(), "t", "u", in); err != nil {
		t.Fatal(err)
	}
	if *repo.created.BrandPronunciation != "Lai-ven-to" {
		t.Fatalf("pronunciation stored as %q", *repo.created.BrandPronunciation)
	}
	bad := map[string][2]string{
		"no brand":              {"", "Lai-ven-to"},
		"same as brand":         {"Livento", "livento"},
		"brand inside":          {"Livento", "Lai Livento"},
		"brand without accents": {"Đông Á", "Dong A"},
		"short brand as a word": {"Ven", "Lai-ven-to"},
		"digits":                {"Livento", "Lai ven 2"},
	}
	for name, pair := range bad {
		in := domain.ProductInput{Name: str("Áo thun"), PriceVND: i64(1), Brand: str(pair[0]), BrandPronunciation: str(pair[1])}
		if _, err := u.CreateProduct(context.Background(), "t", "u", in); !errors.Is(err, domain.ErrProductInvalid) {
			t.Errorf("%s: got %v, want ErrProductInvalid", name, err)
		}
	}
	// Only a whole word counts: "Lai" is not inside "Laila".
	in = domain.ProductInput{Name: str("Áo thun"), PriceVND: i64(1), Brand: str("Lai"), BrandPronunciation: str("Laila")}
	if _, err := u.CreateProduct(context.Background(), "t", "u", in); err != nil {
		t.Fatalf("a brand inside a longer word is fine: %v", err)
	}
}

func TestUpdateProductBrandPronunciationUsesStoredPair(t *testing.T) {
	ctx := context.Background()
	repo := &stubProductRepo{stored: domain.Product{Brand: "Livento"}}
	u := NewProductUsecase(repo)
	if _, err := u.UpdateProduct(ctx, "t", validUUID, domain.ProductInput{BrandPronunciation: str("Lai-ven-to")}); err != nil {
		t.Fatal(err)
	}
	if *repo.updated.BrandPronunciation != "Lai-ven-to" || repo.updated.Brand != nil {
		t.Fatalf("only the pronunciation changes: %+v", repo.updated)
	}
	if _, err := u.UpdateProduct(ctx, "t", validUUID, domain.ProductInput{BrandPronunciation: str("")}); err != nil || *repo.updated.BrandPronunciation != "" {
		t.Fatalf("an empty pronunciation clears it: %v %+v", err, repo.updated)
	}

	repo.stored = domain.Product{}
	if _, err := u.UpdateProduct(ctx, "t", validUUID, domain.ProductInput{BrandPronunciation: str("Lai-ven-to")}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("a pronunciation without a stored brand must be refused: %v", err)
	}

	repo.stored = domain.Product{Brand: "Livento", BrandPronunciation: "Lai-ven-to"}
	if _, err := u.UpdateProduct(ctx, "t", validUUID, domain.ProductInput{Brand: str("")}); err != nil {
		t.Fatal(err)
	}
	if repo.updated.BrandPronunciation == nil || *repo.updated.BrandPronunciation != "" {
		t.Fatalf("clearing the brand clears its pronunciation: %+v", repo.updated)
	}
	if _, err := u.UpdateProduct(ctx, "t", validUUID, domain.ProductInput{Brand: str("Lai")}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("a new brand that the stored pronunciation contains must be refused: %v", err)
	}
	if _, err := u.UpdateProduct(ctx, "t", validUUID, domain.ProductInput{Brand: str(""), BrandPronunciation: str("Lai-ven-to")}); !errors.Is(err, domain.ErrProductInvalid) {
		t.Fatalf("clearing the brand while sending a pronunciation must be refused: %v", err)
	}
}
