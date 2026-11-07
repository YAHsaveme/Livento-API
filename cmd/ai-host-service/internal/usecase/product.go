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

func validID(id string) bool {
	_, err := uuid.Parse(id)
	return err == nil
}

func (u *productUsecase) CreateProduct(ctx context.Context, tenantID, actorID string, in domain.ProductInput) (*domain.Product, error) {
	clean, err := normalizeProduct(in, true)
	if err != nil {
		return nil, err
	}
	// A new product has no stored pair; updates are checked by the repository under the row lock.
	if err := domain.ResolveBrandPronunciation("", "", &clean); err != nil {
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
	// The merged (brand, pronunciation) pair is validated by the repository against the locked row, in the
	// transaction that writes it (domain.ResolveBrandPronunciation).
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
	product, err := u.repo.GetProduct(ctx, tenantID, productID)
	if err != nil {
		return nil, err
	}
	if err := checkClaimRules(*text, "", product.Claims); err != nil {
		return nil, err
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
	if err := u.checkClaimUpdate(ctx, tenantID, productID, claimID, update); err != nil {
		return nil, err
	}
	// Changing the wording means the approval no longer covers it: back to draft for a new review.
	// The repository compares with the stored text and applies this only when the text really changed.
	return u.repo.UpdateClaim(ctx, tenantID, productID, claimID, update)
}

// checkClaimUpdate runs the contradiction rules when an edit leaves the claim live (new wording, or back to
// draft/approved). Archiving or rejecting a claim is how the owner resolves a conflict, so it is never refused.
// ponytail: checked before the write, not under the row lock; two simultaneous saves of opposite claims can
// both pass, and the Runtime planner still leaves such a pair out of the script.
func (u *productUsecase) checkClaimUpdate(ctx context.Context, tenantID, productID, claimID string, update domain.ClaimInput) error {
	if update.Text == nil && update.Status == nil {
		return nil
	}
	product, err := u.repo.GetProduct(ctx, tenantID, productID)
	if err != nil {
		return err
	}
	var stored *domain.Claim
	for i := range product.Claims {
		if product.Claims[i].ID == claimID {
			stored = &product.Claims[i]
		}
	}
	if stored == nil {
		return nil // the repository answers claim not found
	}
	status := stored.Status
	if update.Status != nil {
		status = *update.Status
	}
	if status != domain.ClaimStatusDraft && status != domain.ClaimStatusApproved {
		return nil
	}
	text := stored.Text
	if update.Text != nil {
		text = *update.Text
	}
	return checkClaimRules(text, claimID, product.Claims)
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
