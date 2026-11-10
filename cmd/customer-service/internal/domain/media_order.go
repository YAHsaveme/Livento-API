package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Manually produced photo/video orders (Group 2). An order of N photos charges N photo units and an order of M videos
// charges M video units of the customer's wallet (1 unit = 1 lượt); there is no price and no trading between the two
// kinds. The limits below are product decisions.
const (
	MediaTypePhoto = "photo"
	MediaTypeVideo = "video"

	MaxPhotoQuantity = 10 // app-level cap (was 50); the DB CHECK stays 1..50
	MaxVideoQuantity = 10
	MaxPhotoInputs   = 10
	MaxVideoInputs   = 5
	MaxInputBytes    = 10 << 20
	// Results are produced by the team: a photo is an image, a video is an mp4.
	MaxResultImageBytes = 25 << 20
	MaxResultVideoBytes = 300 << 20
	MaxResultFiles      = 60

	MediaStatusNew            = "new"
	MediaStatusInProgress     = "in_progress"
	MediaStatusNeedsInfo      = "needs_info"
	MediaStatusDelivered      = "delivered"
	MediaStatusRedoInProgress = "redo_in_progress"
	MediaStatusRefunded       = "refunded"
	MediaStatusCancelled      = "cancelled"

	MediaRoleInput  = "input"
	MediaRoleResult = "result"

	FileStatusPending  = "pending"
	FileStatusReady    = "ready"
	FileStatusDeleting = "deleting"
	FileStatusDeleted  = "deleted"

	FixRequested = "requested"
	FixAccepted  = "accepted"
	FixRejected  = "rejected"

	RefundPending = "pending"
	RefundDone    = "done"
)

var (
	ErrMediaDisabled       = errors.New("media orders are disabled")
	ErrUnitsInsufficient   = errors.New("not enough units")
	ErrUnitsUnavailable    = errors.New("unit wallet unavailable")
	ErrUnitsFenced         = errors.New("consumption key was closed by a refund; nothing was charged")
	ErrIdempotencyConflict = errors.New("idempotency key reused with different content")
	ErrStateConflict       = errors.New("order is not in a state that allows this action")
	ErrAlreadyClaimed      = errors.New("order already picked up")
	ErrFileInvalid         = errors.New("uploaded file is missing or invalid")
	ErrFileExpired         = errors.New("file was deleted by the retention policy")
	ErrFixWindowClosed     = errors.New("the fix window is closed")
	ErrFixAlreadyRequested = errors.New("a fix was already requested for this order")
	ErrStorageUnavailable  = errors.New("object storage unavailable")
)

// InsufficientUnitsError says WHICH kind of unit was short ("photo" or "video"); it unwraps to ErrUnitsInsufficient.
type InsufficientUnitsError struct{ Kind string }

func (e *InsufficientUnitsError) Error() string { return "not enough " + e.Kind + " units" }
func (e *InsufficientUnitsError) Unwrap() error { return ErrUnitsInsufficient }

// FieldError is a validation failure naming the offending field; it unwraps to ErrInvalidInput.
type FieldError struct{ Field, Reason string }

func (e *FieldError) Error() string { return e.Field + ": " + e.Reason }
func (e *FieldError) Unwrap() error { return ErrInvalidInput }

func fieldErr(field, reason string) error { return &FieldError{Field: field, Reason: reason} }

// MediaUnitKind is the wallet balance an order of the type is charged to ("photo" or "video"); "" for an unknown type.
func MediaUnitKind(orderType string) string {
	switch orderType {
	case MediaTypePhoto, MediaTypeVideo:
		return orderType
	}
	return ""
}

func MediaMaxQuantity(orderType string) int {
	if orderType == MediaTypeVideo {
		return MaxVideoQuantity
	}
	return MaxPhotoQuantity
}

func MediaMaxInputs(orderType string) int {
	if orderType == MediaTypeVideo {
		return MaxVideoInputs
	}
	return MaxPhotoInputs
}

// InputContentTypes are the only customer uploads accepted, with the extension used in the object key.
var InputContentTypes = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp"}

// ResultContentTypes returns what the team may upload as a result of the order type.
func ResultContentTypes(orderType string) map[string]string {
	if orderType == MediaTypeVideo {
		return map[string]string{"video/mp4": "mp4"}
	}
	return InputContentTypes
}

func MaxResultBytes(orderType string) int64 {
	if orderType == MediaTypeVideo {
		return MaxResultVideoBytes
	}
	return MaxResultImageBytes
}

var FixReasons = map[string]bool{"product_shape_or_color": true, "text_logo_wrong": true, "image_defect": true, "not_per_form": true, "file_broken": true}

// PhotoForm and VideoForm are the validated form of an order, stored as JSON. This is the one place the field list lives.
type PhotoForm struct {
	ProductName   string `json:"product_name"`
	ProductType   string `json:"product_type"`
	Purpose       string `json:"purpose"`
	AspectRatio   string `json:"aspect_ratio"`
	StyleNotes    string `json:"style_notes"`
	MustKeepNotes string `json:"must_keep_notes"`
	MustAvoid     string `json:"must_avoid_notes"`
	MediaBrief
	ImageRole   string   `json:"image_role,omitempty"`
	InputAngles []string `json:"input_angles,omitempty"`
}

type VideoForm struct {
	ProductName     string `json:"product_name"`
	KeyMessage      string `json:"key_message"`
	StyleNotes      string `json:"style_notes"`
	VoiceoverOrText string `json:"voiceover_or_text"`
	CTA             string `json:"cta"`
	AspectRatio     string `json:"aspect_ratio"`
	MustKeepNotes   string `json:"must_keep_notes"`
	MustAvoid       string `json:"must_avoid_notes"`
	MediaBrief
	ProductType     string `json:"product_type,omitempty"`
	Purpose         string `json:"purpose,omitempty"`
	DurationSeconds int    `json:"duration_seconds,omitempty"`
	Pace            string `json:"pace,omitempty"`
	Music           string `json:"music,omitempty"`
	Voice           string `json:"voice,omitempty"`
	Subtitles       string `json:"subtitles,omitempty"`
	OpeningScene    string `json:"opening_scene,omitempty"`
}

var aspectRatioPattern = regexp.MustCompile(`^[1-9][0-9]?:[1-9][0-9]?$`)
var photoPurposes = map[string]bool{"shopee": true, "tiktok": true, "facebook": true, "web": true, "ads": true, "other": true}

// ParseMediaForm strictly decodes the form of the type (unknown fields are rejected), trims and validates it and returns
// the normalized JSON that is stored and hashed.
func ParseMediaForm(orderType string, raw json.RawMessage) (json.RawMessage, error) {
	return ParseMediaFormFor(orderType, raw, 0, nil)
}

// parseMediaFormV1 is the unchanged pre-v2 path (form without form_version, or form_version 1).
func parseMediaFormV1(orderType string, raw json.RawMessage) (json.RawMessage, error) {
	var form any
	switch orderType {
	case MediaTypePhoto:
		form = &PhotoForm{}
	case MediaTypeVideo:
		form = &VideoForm{AspectRatio: "9:16"}
	default:
		return nil, fieldErr("order_type", "must be photo or video")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(form); err != nil {
		return nil, fieldErr("form", "is not a valid "+orderType+" form: "+err.Error())
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		return nil, fieldErr("form", "must be one JSON object")
	}
	var err error
	switch f := form.(type) {
	case *PhotoForm:
		err = f.validate()
	case *VideoForm:
		err = f.validate()
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(form)
}

func (f *PhotoForm) validate() error {
	for _, field := range []struct {
		name string
		v    *string
		max  int
		req  bool
	}{
		{"form.product_name", &f.ProductName, 200, true}, {"form.product_type", &f.ProductType, 100, true},
		{"form.aspect_ratio", &f.AspectRatio, 7, true}, {"form.style_notes", &f.StyleNotes, 2000, false},
		{"form.must_keep_notes", &f.MustKeepNotes, 2000, false}, {"form.must_avoid_notes", &f.MustAvoid, 2000, false},
	} {
		if err := text(field.name, field.v, field.max, field.req); err != nil {
			return err
		}
	}
	if !photoPurposes[f.Purpose] {
		return fieldErr("form.purpose", "must be one of "+codeList(photoPurposes))
	}
	if !aspectRatioPattern.MatchString(f.AspectRatio) {
		return fieldErr("form.aspect_ratio", "must look like 1:1, 4:5 or 9:16")
	}
	if err := f.MediaBrief.validate(); err != nil {
		return err
	}
	if err := choiceOf("form.image_role", f.ImageRole, imageRoles); err != nil {
		return err
	}
	return multiOf("form.input_angles", &f.InputAngles, inputAngles)
}

func (f *VideoForm) validate() error {
	if err := f.MediaBrief.validate(); err != nil {
		return err
	}
	if f.DurationSeconds != 0 && !videoDurations[f.DurationSeconds] {
		return fieldErr("form.duration_seconds", "must be one of 10, 15, 20, 30, 45, 60")
	}
	for _, e := range []struct {
		name, v string
		allowed map[string]bool
	}{
		{"form.purpose", f.Purpose, photoPurposes}, {"form.pace", f.Pace, videoPaces}, {"form.music", f.Music, videoMusic},
		{"form.voice", f.Voice, videoVoices}, {"form.subtitles", f.Subtitles, onOff},
	} {
		if err := choiceOf(e.name, e.v, e.allowed); err != nil {
			return err
		}
	}
	for _, field := range []struct {
		name string
		v    *string
		max  int
		req  bool
	}{
		{"form.product_name", &f.ProductName, 200, true}, {"form.key_message", &f.KeyMessage, 500, true},
		{"form.style_notes", &f.StyleNotes, 2000, false}, {"form.voiceover_or_text", &f.VoiceoverOrText, 2000, false},
		{"form.cta", &f.CTA, 200, false}, {"form.aspect_ratio", &f.AspectRatio, 7, true},
		{"form.product_type", &f.ProductType, 100, false}, {"form.opening_scene", &f.OpeningScene, 300, false},
		{"form.must_keep_notes", &f.MustKeepNotes, 2000, false}, {"form.must_avoid_notes", &f.MustAvoid, 2000, false},
	} {
		if err := text(field.name, field.v, field.max, field.req); err != nil {
			return err
		}
	}
	if !aspectRatioPattern.MatchString(f.AspectRatio) {
		return fieldErr("form.aspect_ratio", "must look like 9:16 or 16:9")
	}
	return nil
}

// text trims the value in place and enforces presence, length (in characters) and no control characters.
// codeList renders the allowed codes, sorted, so an error message cannot drift from the set it describes.
func codeList(m map[string]bool) string {
	codes := make([]string, 0, len(m))
	for c := range m {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	return strings.Join(codes, ", ")
}

func text(name string, v *string, max int, required bool) error {
	*v = strings.TrimSpace(*v)
	if required && *v == "" {
		return fieldErr(name, "is required")
	}
	if len([]rune(*v)) > max {
		return fieldErr(name, fmt.Sprintf("is longer than %d characters", max))
	}
	for _, r := range *v {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return fieldErr(name, "contains control characters")
		}
	}
	return nil
}

// ValidateMessage checks a free-text message (needs-info question, rejection reason, refund reason).
func ValidateMessage(name, v string, max int, required bool) (string, error) {
	err := text(name, &v, max, required)
	return v, err
}

// MediaOrder is one order as the repository reads it.
type MediaOrder struct {
	ID             string
	TenantID       string
	CreatedBy      string
	OrderType      string
	Quantity       int
	UnitsCharged   int // frozen at submit: equals Quantity, charged to the wallet balance of the order type
	Form           json.RawMessage
	Status         string
	IdempotencyKey string
	RequestHash    string
	ConsumeKey     string
	Assignee       *string
	ClaimedAt      *time.Time
	InfoRequest    *string
	DeliveryNote   *string
	DeliveredAt    *time.Time
	PurgeAfter     *time.Time
	FilesPurgedAt  *time.Time
	RefundState    *string
	RefundReason   *string
	Version        int
	CreatedAt      time.Time
	UpdatedAt      time.Time
	Files          []MediaOrderFile
	FixRequest     *MediaFixRequest
	Events         []MediaOrderEvent
}

type MediaOrderFile struct {
	ID          string
	TenantID    string
	OrderID     *string
	Role        string
	ObjectKey   string
	FileName    string
	ContentType string
	SizeBytes   int64
	Status      string
	UploadedBy  string
	CreatedAt   time.Time
	ReadyAt     *time.Time
	DeletedAt   *time.Time
	// DeliveredAt marks a result the customer may see; a result attached during a redo stays NULL until the next delivery.
	DeliveredAt *time.Time
}

type MediaFixRequest struct {
	ID             string
	OrderID        string
	Reason         string
	FileIDs        []string
	Note           string
	Status         string
	DecisionReason *string
	DecidedAt      *time.Time
	CreatedAt      time.Time
}

type MediaOrderEvent struct {
	EventType string
	ActorKind string
	ActorID   string
	Detail    json.RawMessage
	CreatedAt time.Time
}

// MediaOrderNote is an internal team note. It is team-only by construction: no customer view, and no MediaOrder field, carries it.
type MediaOrderNote struct {
	ID        int64
	Author    string
	Body      string
	CreatedAt time.Time
}

// MediaNoteMaxChars is the longest note.
const MediaNoteMaxChars = 2000

// MediaOrderFilter selects the team queue. Zero values mean "any".
type MediaOrderFilter struct {
	TenantID  string
	Statuses  []string
	OrderType string
	Assignee  string // "unassigned", "me" resolved by the caller to a uuid, or a uuid
	Newest    bool
	Limit     int
	Offset    int
}

// OrderCode is the short reference printed in emails and shown to both sides.
func OrderCode(id string) string {
	id = strings.ReplaceAll(id, "-", "")
	if len(id) > 8 {
		id = id[:8]
	}
	return strings.ToUpper(id)
}

const (
	IntentPending   = "pending"
	IntentConsumed  = "consumed"
	IntentCompleted = "completed"
	// IntentRefunding is persisted BEFORE the external refund: from then on the attempt (and its wallet key) is never reused.
	IntentRefunding = "refunding"
	IntentRefunded  = "refunded"
)

// MediaFileProof is what verifying an upload established. FinalKey is the immutable server-side copy that gets stored; the
// browser-writable upload key is never used again.
type MediaFileProof struct {
	Size     int64
	ETag     string
	FinalKey string
}

// MediaIntent is the durable record of one unit charge attempt for an order.
type MediaIntent struct {
	OrderID        string
	Attempt        int
	TenantID       string
	IdempotencyKey string
	RequestHash    string
	Actor          string
	Kind           string // unit kind charged: photo or video
	Amount         int
	ConsumeKey     string
	State          string
	UpdatedAt      time.Time
}

// MediaConsumeKey is the wallet key of one attempt: a refunded attempt is never reused, so a retry really charges again.
func MediaConsumeKey(orderID string, attempt int) string {
	return fmt.Sprintf("media-order:%s:%d", orderID, attempt)
}

// MediaRefundKey is the wallet refund key paired with a consume key.
func MediaRefundKey(consumeKey string) string {
	return "media-order-refund:" + strings.TrimPrefix(consumeKey, "media-order:")
}
