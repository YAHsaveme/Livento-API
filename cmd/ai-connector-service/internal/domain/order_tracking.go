package domain

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"
)

// "Chốt qua comment" (closed intent from live comments). Never a sale: no stock, reservation or revenue.
// No viewer text or phone crosses these types into storage or the API. Since A8 the commenter's name, author id and
// comment link are stored for the shop team, per closing claim, only in order_intent_closers (000118, 90 days).

var (
	ErrOrderTrackingSessionNotFound = errors.New("order tracking: session not found")
	ErrOrderTrackingLocked          = errors.New("order tracking: settings are locked for this session state")
	ErrOrderTrackingExpired         = errors.New("order tracking: retention expired")
	ErrOrderTrackingValidation      = errors.New("order tracking: invalid settings")
)

type OrderIntentStatus string

const (
	OrderIntentRecorded    OrderIntentStatus = "recorded"
	OrderIntentRepeat      OrderIntentStatus = "repeat"
	OrderIntentNeedsInfo   OrderIntentStatus = "needs_info"
	OrderIntentNeedsReview OrderIntentStatus = "needs_review"
	OrderIntentIgnored     OrderIntentStatus = "ignored"
)

// OrderCode is one configured session code as the comment parser and the ingest transaction see it.
type OrderCode struct {
	ID        string
	Code      string
	Accepting bool
}

// OrderTrackingIngestConfig is what ingest needs before parsing; Enabled=false means do nothing.
type OrderTrackingIngestConfig struct {
	Enabled bool
	Codes   []OrderCode
}

// OrderIntentRecord is one parsed comment ready for the single ingest transaction.
type OrderIntentRecord struct {
	TenantID   string
	SessionID  string
	SourceHash string // hex sha256(tenant, session, comment key)
	Status     OrderIntentStatus
	CodeID     string // "" when the comment named no configured code
	Quantity   int    // 1..10 for recorded, else 0
	Reason     string
	Hidden     bool // the platform hid the author: never counted as a person
	// Raw author identity, used ONLY to derive the HMAC actor key inside the transaction; never stored.
	Platform   string
	AccountID  string
	AuthorID   string
	OccurredAt time.Time
	// Best-effort closer identity (A8), stored only in order_intent_closers: either may be empty when the platform
	// hides the commenter or sends no permalink. Never needed for counting.
	AuthorName string
	CommentURL string
	// CommentText is what the viewer wrote, shown next to the closer row (000119); never needed for counting.
	CommentText string
	// VideoOffsetSeconds is where in the Facebook video the comment was written (000120); nil when unknown.
	VideoOffsetSeconds *int
}

// OrderIntentOutcome reports what the transaction did; Duplicate/Conflict mean nothing was counted.
type OrderIntentOutcome struct {
	Status    OrderIntentStatus
	Duplicate bool
	Conflict  bool
	Skipped   string // non-empty: tracking not active for this comment (reason code)
	// CloserErr is set when the closer identity could not be stored; the count was still recorded.
	CloserErr error
}

type OrderCodeInput struct {
	SessionProductID string `json:"session_product_id,omitempty"`
	ProductID        string `json:"product_id,omitempty"`
	Code             string `json:"code"`
	Accepting        *bool  `json:"accepting,omitempty"`
}

type OrderSettingsInput struct {
	Enabled bool             `json:"enabled"`
	Codes   []OrderCodeInput `json:"codes"`
}

type OrderSettingsCode struct {
	SessionProductID string `json:"session_product_id"`
	ProductID        string `json:"product_id"`
	ProductName      string `json:"product_name"`
	Code             string `json:"code"`
	Accepting        bool   `json:"accepting"`
}

type OrderSettingsProduct struct {
	SessionProductID string `json:"session_product_id"`
	ProductID        string `json:"product_id"`
	ProductName      string `json:"product_name"`
}

type OrderSettingsView struct {
	Enabled           bool                   `json:"enabled"`
	Editable          bool                   `json:"editable"`
	SessionStatus     string                 `json:"session_status"`
	TrackingStartedAt *time.Time             `json:"tracking_started_at"`
	ExpiresAt         *time.Time             `json:"expires_at"`
	Codes             []OrderSettingsCode    `json:"codes"`
	Products          []OrderSettingsProduct `json:"products"`
}

// OrderStatsRow is one stats row joined to its code (code_id NULL = session total, Code "").
type OrderStatsRow struct {
	Code             string
	ProductName      string
	Accepting        bool
	RecordedComments int
	RecordedQuantity int
	KnownPeople      int
	HiddenComments   int
	NeedsInfo        int
	NeedsReview      int
}

// OrderTrackingSnapshot is the raw read; the usecase turns it into the API shape.
type OrderTrackingSnapshot struct {
	Configured        bool
	Enabled           bool
	SessionEndedAt    *time.Time
	TrackingStartedAt *time.Time
	ExpiresAt         *time.Time
	LastRecordedAt    *time.Time
	Watermark         int64
	Session           OrderStatsRow   // session totals (Code "")
	PerCode           []OrderStatsRow // one per configured code, display order
	ReadAt            time.Time
}

type OrderTrackingRepository interface {
	LoadOrderIngestConfig(ctx context.Context, tenantID, sessionID string) (OrderTrackingIngestConfig, error)
	RecordOrderIntent(ctx context.Context, record OrderIntentRecord) (OrderIntentOutcome, error)
	GetOrderSettings(ctx context.Context, tenantID, sessionID string, now time.Time) (OrderSettingsView, error)
	PutOrderSettings(ctx context.Context, tenantID, sessionID string, input OrderSettingsInput, now time.Time) (OrderSettingsView, error)
	ReadOrderTracking(ctx context.Context, tenantID, sessionID string, now time.Time) (OrderTrackingSnapshot, error)
	// SweepOrderTracking deletes claims and secrets 24 h after the session ended (or once retention expired) and
	// results past expires_at, across tenants, and reports what it removed.
	SweepOrderTracking(ctx context.Context, now time.Time) (OrderSweepCounts, error)
	// CanSweepOrderTracking reports whether the connected role may run the cross-tenant sweep.
	CanSweepOrderTracking(ctx context.Context) (bool, error)
}

// OrderCloser is one closing claim with who made it: one row per person per code, or one per comment when the
// platform hid the commenter.
type OrderCloser struct {
	ID           string    `json:"id"`
	Platform     string    `json:"platform"`
	AuthorID     *string   `json:"author_id"`
	AuthorName   *string   `json:"author_name"`
	AuthorHidden bool      `json:"author_hidden"`
	Code         string    `json:"code"`
	ProductName  string    `json:"product_name"`
	Quantity     int       `json:"quantity"`
	ClosedAt     time.Time `json:"closed_at"`
	CommentURL   *string   `json:"comment_url"`
	CommentText  *string   `json:"comment_text"`
	// VideoOffsetSeconds is the "0:24" Facebook shows next to the comment on the replay; nil when unknown.
	VideoOffsetSeconds *int    `json:"video_offset_seconds"`
	ProfileURL         *string `json:"profile_url"`
}

// OrderClosersSummary counts every unexpired row of the session, not only the returned page.
type OrderClosersSummary struct {
	Closings       int     `json:"closings"`
	Hidden         int     `json:"hidden"`
	DistinctPeople int     `json:"distinct_people"`
	QuantityTotal  int     `json:"quantity_total"`
	HiddenRate     float64 `json:"hidden_rate"`
}

type OrderClosersSnapshot struct {
	Closers []OrderCloser
	Summary OrderClosersSummary
}

// OrderCloserRepository is the A8 store next to OrderTrackingRepository (same Postgres type); the ingest write
// itself happens inside RecordOrderIntent.
type OrderCloserRepository interface {
	ListOrderClosers(ctx context.Context, tenantID, sessionID string, limit int, now time.Time) (OrderClosersSnapshot, error)
	// DeleteOrderClosers erases the session's closer rows; authorID "" erases all of them. Returns the row count.
	DeleteOrderClosers(ctx context.Context, tenantID, sessionID, authorID string) (int64, error)
	// SweepOrderClosers deletes at most batch rows past their 90-day expiry, across tenants.
	SweepOrderClosers(ctx context.Context, now time.Time, batch int) (int64, error)
}

type OrderSweepCounts struct {
	ClaimsDeleted  int64
	SecretsCleared int64
	ResultsDeleted int64
}

// OrderSourceHash is the dedupe key of one source comment: sha256(tenant, session, comment key) in hex.
func OrderSourceHash(tenantID, sessionID, commentKey string) string {
	sum := sha256.Sum256([]byte(tenantID + "\x00" + sessionID + "\x00" + commentKey))
	return hex.EncodeToString(sum[:])
}

// OrderActorKey is HMAC-SHA256(per-session secret, platform, account, author). Internal only, never returned.
func OrderActorKey(secret []byte, platform, accountID, authorID string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(platform + "\x00" + accountID + "\x00" + authorID))
	return mac.Sum(nil)
}

// Session states for the settings lock.
func OrderSettingsEditable(status string) bool {
	switch status {
	case "draft", "scheduled", "preparing", "ready":
		return true
	}
	return false
}

func OrderSessionRunning(status string) bool {
	return status == "live" || status == "paused"
}
