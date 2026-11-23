package domain

import (
	"context"
	"errors"
	"time"

	"github.com/livento/livento/pkg/claimsafety"
)

// Product catalog management (P0-FB-023). The tables come from migration 000015 and are read by
// ai-connector (AI context, merchant preparation). Nothing wrote them before this module.
//
// One product has one default variant that carries the price and stock the merchant edits.
// A claim is a fact the AI may say; only an APPROVED claim reaches the AI, and editing an
// approved claim sends it back to draft so the new wording is approved again.

const (
	ProductStatusDraft      = "draft"
	ProductStatusActive     = "active"
	ProductStatusOutOfStock = "out_of_stock"
	ProductStatusArchived   = "archived"

	ClaimStatusDraft    = "draft"
	ClaimStatusApproved = "approved"
	ClaimStatusRejected = "rejected"
	ClaimStatusArchived = "archived"
)

var (
	ErrProductNotFound = errors.New("product not found")
	ErrClaimNotFound   = errors.New("claim not found")
	ErrSessionNotFound = errors.New("session not found")
	ErrSKUTaken        = errors.New("sku already used in this workspace")
	ErrSessionLocked   = errors.New("session products can only change before the session is prepared")
	ErrProductInUse    = errors.New("product is used by a session that already started preparing content")
	ErrClaimStale      = errors.New("claim wording changed since it was loaded")
	ErrProductInvalid  = errors.New("invalid product")
)

type Product struct {
	ID                 string    `json:"id"`
	TenantID           string    `json:"tenant_id"`
	SKU                string    `json:"sku,omitempty"`
	Name               string    `json:"name"`
	ShortDescription   string    `json:"short_description"`
	Description        string    `json:"description"`
	Brand              string    `json:"brand,omitempty"`
	BrandPronunciation string    `json:"brand_pronunciation,omitempty"` // how the brand is spoken: "Lai-ven-to" for "Livento"
	Category           string    `json:"category,omitempty"`
	Status             string    `json:"status"`
	PriceVND           int64     `json:"price_vnd"`
	Stock              int       `json:"stock"`
	ApprovedClaims     int       `json:"approved_claims"`
	PendingClaims      int       `json:"pending_claims"`
	Claims             []Claim   `json:"claims,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type Claim struct {
	ID        string    `json:"id"`
	ProductID string    `json:"product_id"`
	Type      string    `json:"claim_type"`
	Text      string    `json:"claim_text"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ProductInput carries create and update fields. Nil pointers on update mean "unchanged".
type ProductInput struct {
	Name               *string `json:"name"`
	SKU                *string `json:"sku"`
	ShortDescription   *string `json:"short_description"`
	Description        *string `json:"description"`
	Brand              *string `json:"brand"`
	BrandPronunciation *string `json:"brand_pronunciation"` // "" clears; clearing the brand also clears it
	Category           *string `json:"category"`
	Status             *string `json:"status"`
	PriceVND           *int64  `json:"price_vnd"`
	Stock              *int    `json:"stock"`
}

type ClaimInput struct {
	Type   *string `json:"claim_type"`
	Text   *string `json:"claim_text"`
	Status *string `json:"status"`
	// ExpectedText is required to approve: the wording the approver actually read. If the stored
	// wording changed meanwhile, the approval is refused instead of covering text nobody reviewed.
	ExpectedText *string `json:"expected_text,omitempty"`
	// ConfirmedRisk: the owner confirmed a wording the server flags as a health or absolute promise (claimsafety.RiskyPhrases).
	ConfirmedRisk bool `json:"confirmed_risk,omitempty"`
	// ApprovedText is the cleaned wording for an approval of existing text. The repository
	// writes it only if ExpectedText still matches the stored wording.
	ApprovedText *string `json:"-"`
}

// ClaimTextError refuses a claim the AI may never say (phone number, link, profanity, a 100% discount): HTTP 400
// CLAIM_TEXT_NOT_ALLOWED. It is also an ErrProductInvalid.
type ClaimTextError struct{ Message string }

func (e *ClaimTextError) Error() string { return e.Message }
func (e *ClaimTextError) Unwrap() error { return ErrProductInvalid }

// ClaimRiskError asks the owner to confirm a claim that sounds like a health or absolute promise: HTTP 409
// CLAIM_RISK_CONFIRMATION_REQUIRED; the request is resent with confirmed_risk: true.
type ClaimRiskError struct{ Phrases []string }

func (e *ClaimRiskError) Error() string { return claimsafety.RiskMessage(e.Phrases) }

// SessionProducts is the ordered set of products a session may talk about.
type SessionProducts struct {
	SessionID  string   `json:"session_id"`
	ProductIDs []string `json:"product_ids"`
	Locked     bool     `json:"locked"`
}

// ProductRepository: every method is scoped by tenantID in SQL (never rely on row-level security alone).
type ProductRepository interface {
	CreateProduct(ctx context.Context, tenantID, actorID string, in ProductInput) (*Product, error)
	UpdateProduct(ctx context.Context, tenantID, productID string, in ProductInput) (*Product, error)
	ListProducts(ctx context.Context, tenantID string, includeArchived bool) ([]*Product, error)
	GetProduct(ctx context.Context, tenantID, productID string) (*Product, error)

	CreateClaim(ctx context.Context, tenantID, productID, actorID, claimType, text string) (*Claim, error)
	UpdateClaim(ctx context.Context, tenantID, productID, claimID string, in ClaimInput) (*Claim, error)

	GetSessionProducts(ctx context.Context, tenantID, sessionID string) (*SessionProducts, error)
	SetSessionProducts(ctx context.Context, tenantID, sessionID string, productIDs []string) (*SessionProducts, error)
}

type ProductUsecase interface {
	CreateProduct(ctx context.Context, tenantID, actorID string, in ProductInput) (*Product, error)
	UpdateProduct(ctx context.Context, tenantID, productID string, in ProductInput) (*Product, error)
	ArchiveProduct(ctx context.Context, tenantID, productID string) (*Product, error)
	ListProducts(ctx context.Context, tenantID string, includeArchived bool) ([]*Product, error)
	GetProduct(ctx context.Context, tenantID, productID string) (*Product, error)

	CreateClaim(ctx context.Context, tenantID, productID, actorID string, in ClaimInput) (*Claim, error)
	UpdateClaim(ctx context.Context, tenantID, productID, claimID string, in ClaimInput) (*Claim, error)

	GetSessionProducts(ctx context.Context, tenantID, sessionID string) (*SessionProducts, error)
	SetSessionProducts(ctx context.Context, tenantID, sessionID string, productIDs []string) (*SessionProducts, error)
}
