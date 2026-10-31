package usecase

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-host-service/internal/domain"
	"golang.org/x/text/unicode/norm"
)

const (
	maxPriceVND       = 100_000_000_000 // fits NUMERIC(14,2)
	maxStock          = 1_000_000
	maxSessionProduct = 50

	maxPronunciationChars     = 120 // matches the VARCHAR(120) column
	maxPronunciationSyllables = 8
)

var claimTypes = map[string]bool{
	"feature": true, "benefit": true, "ingredient": true, "usage": true, "warranty": true,
	"shipping": true, "promotion": true, "compliance": true, "limitation": true, "faq": true,
}

type productUsecase struct {
	repo domain.ProductRepository
}

func NewProductUsecase(repo domain.ProductRepository) domain.ProductUsecase {
	return &productUsecase{repo: repo}
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrProductInvalid, fmt.Sprintf(format, args...))
}

// clean trims and rejects NUL (PostgreSQL cannot store it) and over-long text.
func clean(field string, value *string, max int, required bool) (*string, error) {
	if value == nil {
		if required {
			return nil, invalid("%s is required", field)
		}
		return nil, nil
	}
	text := strings.TrimSpace(norm.NFC.String(*value))
	if strings.ContainsRune(text, 0) || !utf8.ValidString(text) {
		return nil, invalid("%s has invalid characters", field)
	}
	if utf8.RuneCountInString(text) > max {
		return nil, invalid("%s is longer than %d characters", field, max)
	}
	if required && text == "" {
		return nil, invalid("%s is required", field)
	}
	return &text, nil
}

func normalizeProduct(in domain.ProductInput, creating bool) (domain.ProductInput, error) {
	var err error
	out := domain.ProductInput{}
	if out.Name, err = clean("name", in.Name, 255, creating); err != nil {
		return out, err
	}
	if out.Name != nil && utf8.RuneCountInString(*out.Name) < 2 {
		return out, invalid("name needs at least 2 characters")
	}
	if out.SKU, err = clean("sku", in.SKU, 128, false); err != nil {
		return out, err
	}
	if out.ShortDescription, err = clean("short_description", in.ShortDescription, 500, false); err != nil {
		return out, err
	}
	if out.Description, err = clean("description", in.Description, 4000, false); err != nil {
		return out, err
	}
	if out.Brand, err = clean("brand", in.Brand, 255, false); err != nil {
		return out, err
	}
	if out.BrandPronunciation, err = clean("brand_pronunciation", in.BrandPronunciation, 1000, false); err != nil {
		return out, err
	}
	if out.BrandPronunciation != nil {
		pron, err := normalizePronunciation(*out.BrandPronunciation)
		if err != nil {
			return out, err
		}
		out.BrandPronunciation = &pron
	}
	if out.Category, err = clean("category", in.Category, 255, false); err != nil {
		return out, err
	}
	if in.Status != nil {
		switch *in.Status {
		case domain.ProductStatusDraft, domain.ProductStatusActive, domain.ProductStatusOutOfStock, domain.ProductStatusArchived:
			status := *in.Status
			out.Status = &status
		default:
			return out, invalid("status is not supported")
		}
	} else if creating {
		status := domain.ProductStatusActive
		out.Status = &status
	}
	if in.PriceVND != nil {
		if *in.PriceVND < 0 || *in.PriceVND > maxPriceVND {
			return out, invalid("price_vnd must be between 0 and %d", int64(maxPriceVND))
		}
		out.PriceVND = in.PriceVND
	} else if creating {
		return out, invalid("price_vnd is required")
	}
	if in.Stock != nil {
		if *in.Stock < 0 || *in.Stock > maxStock {
			return out, invalid("stock must be between 0 and %d", maxStock)
		}
		out.Stock = in.Stock
	} else if creating {
		zero := 0
		out.Stock = &zero
	}
	return out, nil
}

// normalizePronunciation keeps letters, spaces and hyphens only. A run of spaces and hyphens becomes one
// hyphen when it holds a hyphen, otherwise one space, so "Lai - ven  to" is stored as "Lai-ven to".
// An empty value stays empty: on update it clears the stored pronunciation.
func normalizePronunciation(value string) (string, error) {
	var out strings.Builder
	syllables, sep, inWord := 0, "", false
	for _, r := range value {
		switch {
		case unicode.IsLetter(r) || (inWord && unicode.IsMark(r)):
			if !inWord {
				if syllables > 0 {
					out.WriteString(sep)
				}
				syllables++
				sep, inWord = "", true
			}
			out.WriteRune(r)
		case r == '-':
			sep, inWord = "-", false
		case unicode.IsSpace(r):
			if sep == "" {
				sep = " "
			}
			inWord = false
		default:
			return "", invalid("Cách đọc thương hiệu chỉ được dùng chữ cái, dấu cách hoặc gạch nối")
		}
	}
	pron := out.String()
	if pron == "" {
		return "", nil
	}
	if n := utf8.RuneCountInString(pron); n < 2 || n > maxPronunciationChars {
		return "", invalid("Cách đọc thương hiệu cần từ 2 đến %d ký tự", maxPronunciationChars)
	}
	if syllables > maxPronunciationSyllables {
		return "", invalid("Cách đọc thương hiệu chỉ được tối đa %d âm tiết", maxPronunciationSyllables)
	}
	return pron, nil
}

// foldWords lowercases, drops Vietnamese diacritics (đ becomes d) and splits on anything that is not a letter or digit.
func foldWords(s string) []string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			continue
		case r == 'đ':
			b.WriteRune('d')
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	return strings.Fields(b.String())
}

func containsWords(haystack, needle []string) bool {
	if len(needle) == 0 {
		return false
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j, word := range needle {
			if haystack[i+j] != word {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// checkBrandPronunciation validates the pair that will be stored. A pronunciation needs a brand, and it must
// not still contain the brand itself: the Runtime replaces the brand by its pronunciation in spoken text.
func checkBrandPronunciation(brand, pron string) error {
	if pron == "" {
		return nil
	}
	if strings.TrimSpace(brand) == "" {
		return invalid("Hãy nhập tên thương hiệu trước khi nhập cách đọc thương hiệu")
	}
	if containsWords(foldWords(pron), foldWords(brand)) {
		return invalid("Cách đọc không được chứa lại tên thương hiệu, hãy viết theo âm đọc, ví dụ Lai-ven-to")
	}
	return nil
}

func valueOr(value *string, fallback string) string {
	if value == nil {
		return fallback
	}
	return *value
}

func validID(id string) bool {
	_, err := uuid.Parse(id)
	return err == nil
}

func (u *productUsecase) CreateProduct(ctx context.Context, tenantID, actorID string, in domain.ProductInput) (*domain.Product, error) {
	clean, err := normalizeProduct(in, true)
	if err != nil {
		return nil, err
	}
	if err := checkBrandPronunciation(valueOr(clean.Brand, ""), valueOr(clean.BrandPronunciation, "")); err != nil {
		return nil, err
	}
	return u.repo.CreateProduct(ctx, tenantID, actorID, clean)
}

func (u *productUsecase) UpdateProduct(ctx context.Context, tenantID, productID string, in domain.ProductInput) (*domain.Product, error) {
	if !validID(productID) {
		return nil, domain.ErrProductNotFound
	}
	clean, err := normalizeProduct(in, false)
	if err != nil {
		return nil, err
	}
	if clean.Brand != nil || clean.BrandPronunciation != nil {
		// The pair is checked as it will be stored, so an update that sends only one side still sees the other.
		// The CHECK constraint of migration 000096 backs this up if a concurrent update clears the brand.
		current, err := u.repo.GetProduct(ctx, tenantID, productID)
		if err != nil {
			return nil, err
		}
		brand := valueOr(clean.Brand, current.Brand)
		pron := valueOr(clean.BrandPronunciation, current.BrandPronunciation)
		if strings.TrimSpace(brand) == "" && clean.BrandPronunciation == nil && pron != "" {
			// Clearing the brand clears its pronunciation instead of refusing the edit.
			cleared := ""
			clean.BrandPronunciation = &cleared
			pron = ""
		}
		if err := checkBrandPronunciation(brand, pron); err != nil {
			return nil, err
		}
	}
	return u.repo.UpdateProduct(ctx, tenantID, productID, clean)
}

func (u *productUsecase) ArchiveProduct(ctx context.Context, tenantID, productID string) (*domain.Product, error) {
	archived := domain.ProductStatusArchived
	return u.UpdateProduct(ctx, tenantID, productID, domain.ProductInput{Status: &archived})
}

func (u *productUsecase) ListProducts(ctx context.Context, tenantID string, includeArchived bool) ([]*domain.Product, error) {
	return u.repo.ListProducts(ctx, tenantID, includeArchived)
}

func (u *productUsecase) GetProduct(ctx context.Context, tenantID, productID string) (*domain.Product, error) {
	if !validID(productID) {
		return nil, domain.ErrProductNotFound
	}
	return u.repo.GetProduct(ctx, tenantID, productID)
}

func claimText(in domain.ClaimInput, creating bool) (*string, error) {
	text, err := clean("claim_text", in.Text, 500, creating)
	if err != nil {
		return nil, err
	}
	if text != nil && utf8.RuneCountInString(*text) < 5 {
		return nil, invalid("claim_text needs at least 5 characters")
	}
	return text, nil
}

func (u *productUsecase) CreateClaim(ctx context.Context, tenantID, productID, actorID string, in domain.ClaimInput) (*domain.Claim, error) {
	if !validID(productID) {
		return nil, domain.ErrProductNotFound
	}
	text, err := claimText(in, true)
	if err != nil {
		return nil, err
	}
	claimType := "feature"
	if in.Type != nil {
		claimType = *in.Type
	}
	if !claimTypes[claimType] {
		return nil, invalid("claim_type is not supported")
	}
	// A new claim is always a draft: the merchant approves it as a separate, explicit step.
	return u.repo.CreateClaim(ctx, tenantID, productID, actorID, claimType, *text)
}

func (u *productUsecase) UpdateClaim(ctx context.Context, tenantID, productID, claimID string, in domain.ClaimInput) (*domain.Claim, error) {
	if !validID(productID) || !validID(claimID) {
		return nil, domain.ErrClaimNotFound
	}
	text, err := claimText(in, false)
	if err != nil {
		return nil, err
	}
	update := domain.ClaimInput{Text: text}
	if in.ExpectedText != nil {
		expected, err := clean("expected_text", in.ExpectedText, 500, false)
		if err != nil {
			return nil, err
		}
		update.ExpectedText = expected
	}
	if in.Type != nil {
		if !claimTypes[*in.Type] {
			return nil, invalid("claim_type is not supported")
		}
		update.Type = in.Type
	}
	if in.Status != nil {
		switch *in.Status {
		case domain.ClaimStatusDraft, domain.ClaimStatusApproved, domain.ClaimStatusRejected, domain.ClaimStatusArchived:
			update.Status = in.Status
		default:
			return nil, invalid("status is not supported")
		}
	}
	if text == nil && update.Type == nil && update.Status == nil {
		return nil, invalid("nothing to update")
	}
	if update.Status != nil && *update.Status == domain.ClaimStatusApproved && update.ExpectedText == nil {
		return nil, invalid("expected_text is required to approve a claim")
	}
	// Changing the wording means the approval no longer covers it: back to draft for a new review.
	// The repository compares with the stored text and applies this only when the text really changed.
	return u.repo.UpdateClaim(ctx, tenantID, productID, claimID, update)
}

func (u *productUsecase) GetSessionProducts(ctx context.Context, tenantID, sessionID string) (*domain.SessionProducts, error) {
	if !validID(sessionID) {
		return nil, domain.ErrSessionNotFound
	}
	return u.repo.GetSessionProducts(ctx, tenantID, sessionID)
}

func (u *productUsecase) SetSessionProducts(ctx context.Context, tenantID, sessionID string, productIDs []string) (*domain.SessionProducts, error) {
	if !validID(sessionID) {
		return nil, domain.ErrSessionNotFound
	}
	if len(productIDs) > maxSessionProduct {
		return nil, invalid("a session can use at most %d products", maxSessionProduct)
	}
	seen := make(map[string]bool, len(productIDs))
	ordered := make([]string, 0, len(productIDs))
	for _, id := range productIDs {
		if !validID(id) {
			return nil, invalid("product id is not valid")
		}
		id = strings.ToLower(id)
		if seen[id] {
			continue
		}
		seen[id] = true
		ordered = append(ordered, id)
	}
	return u.repo.SetSessionProducts(ctx, tenantID, sessionID, ordered)
}
