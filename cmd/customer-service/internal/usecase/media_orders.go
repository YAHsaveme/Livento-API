package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/livento/livento/cmd/customer-service/internal/domain"
	"github.com/livento/livento/cmd/customer-service/internal/repository"
	"github.com/livento/livento/pkg/storage"
)

// MediaOrderStore is the persistence the media-order flow needs (implemented by the Postgres repository).
type MediaOrderStore interface {
	CreateMediaUploadFile(ctx context.Context, f domain.MediaOrderFile) error
	FindMediaOrderByKey(ctx context.Context, tenant, key string) (*domain.MediaOrder, error)
	PendingMediaFiles(ctx context.Context, tenant, orderID, role string, ids []string) ([]domain.MediaOrderFile, error)
	InsertMediaOrder(ctx context.Context, o *domain.MediaOrder, sizes map[string]int64) error
	ListMediaOrders(ctx context.Context, tenant string, f domain.MediaOrderFilter) ([]domain.MediaOrder, error)
	GetMediaOrder(ctx context.Context, tenant, id string) (*domain.MediaOrder, error)
	GetMediaFile(ctx context.Context, tenant, orderID, fileID string) (*domain.MediaOrderFile, error)
	BeginMediaRefund(ctx context.Context, tenant, id string, from []string, to, kind, actor, reason string, purgeDays int) (*domain.MediaOrder, error)
	FinishMediaRefund(ctx context.Context, id string) error
	ReplyMediaInfo(ctx context.Context, tenant, id, user, message string, sizes map[string]int64) (*domain.MediaOrder, error)
	CountMediaInputs(ctx context.Context, tenant, id string) (int, error)
	CreateMediaFix(ctx context.Context, tenant, id, user, reason, note string, fileIDs []string, window time.Duration) (*domain.MediaOrder, error)
	ClaimMediaOrder(ctx context.Context, id, operator string) (*domain.MediaOrder, error)
	MediaNeedsInfo(ctx context.Context, id, operator, message string) (*domain.MediaOrder, error)
	AttachMediaResults(ctx context.Context, id, operator string, sizes map[string]int64) (*domain.MediaOrder, error)
	DeliverMediaOrder(ctx context.Context, id, operator, note string, purgeDays int) (*domain.MediaOrder, error)
	DecideMediaFix(ctx context.Context, id, operator string, accept bool, reason string) (*domain.MediaOrder, error)
	PendingMediaRefunds(ctx context.Context, limit int) ([]domain.MediaOrder, error)
	MediaFilesToPurge(ctx context.Context, orphanAfter time.Duration, limit int) ([]domain.MediaOrderFile, error)
	MarkMediaFileDeleted(ctx context.Context, f domain.MediaOrderFile) error
}

// MediaObjects is the object storage (pkg/storage S3Client satisfies it).
type MediaObjects interface {
	GeneratePresignedUploadURL(ctx context.Context, objectKey, contentType string, lifetime time.Duration) (string, error)
	GeneratePresignedDownloadURL(ctx context.Context, objectKey string, lifetime time.Duration) (string, error)
	HeadObject(ctx context.Context, objectKey string) (storage.ObjectInfo, error)
	DeleteObject(ctx context.Context, objectKey string) error
}

// MediaWallet is the credit wallet (usage-service) as seen by this flow.
type MediaWallet interface {
	ConsumeWallet(ctx context.Context, tenantID string, amount int64, key, actor, reason string) error
	RefundWallet(ctx context.Context, tenantID, consumeKey string, amount int64, refundKey, actor, reason string) error
}

type MediaOrdersConfig struct {
	Enabled       bool
	Prefix        string        // object key prefix, no slashes at the ends
	RetentionDays int           // files are deleted this many days after delivery / cancel / refund
	UploadTTL     time.Duration // presigned PUT lifetime
	DownloadTTL   time.Duration // presigned GET lifetime
	FixWindow     time.Duration // one objective-error fix may be requested this long after delivery
	OrphanAfter   time.Duration // an upload never attached to an order is deleted after this
}

func (c MediaOrdersConfig) withDefaults() MediaOrdersConfig {
	if c.Prefix == "" {
		c.Prefix = "media-orders"
	}
	if c.RetentionDays <= 0 {
		c.RetentionDays = 30
	}
	if c.UploadTTL <= 0 {
		c.UploadTTL = 15 * time.Minute
	}
	if c.DownloadTTL <= 0 {
		c.DownloadTTL = 5 * time.Minute
	}
	if c.FixWindow <= 0 {
		c.FixWindow = 7 * 24 * time.Hour
	}
	if c.OrphanAfter <= 0 {
		c.OrphanAfter = 24 * time.Hour
	}
	return c
}

type MediaOrders struct {
	store   MediaOrderStore
	objects MediaObjects
	wallet  MediaWallet
	cfg     MediaOrdersConfig
	log     *slog.Logger
}

func NewMediaOrders(store MediaOrderStore, objects MediaObjects, wallet MediaWallet, cfg MediaOrdersConfig, log *slog.Logger) *MediaOrders {
	if log == nil {
		log = slog.Default()
	}
	return &MediaOrders{store: store, objects: objects, wallet: wallet, cfg: cfg.withDefaults(), log: log}
}

func (m *MediaOrders) Enabled() bool { return m != nil && m.cfg.Enabled }

func (m *MediaOrders) RetentionDays() int { return m.cfg.RetentionDays }

func (m *MediaOrders) FixWindow() time.Duration { return m.cfg.FixWindow }

// UploadTicket is what the browser needs to PUT one file straight to object storage.
type UploadTicket struct {
	FileID    string
	UploadURL string
	Headers   map[string]string
	ExpiresAt time.Time
}

var mediaIDNamespace = uuid.MustParse("6f1d0f3e-5f0b-4c55-9c0e-7a2f5a1d2b11")

func cleanFileName(name string, ext string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\"`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(path.Base(strings.ReplaceAll(name, `\`, "/"))))
	if r := []rune(name); len(r) > 120 {
		name = string(r[len(r)-120:])
	}
	if name == "" || name == "." {
		name = "file." + ext
	}
	return name
}

func (m *MediaOrders) presign(ctx context.Context, tenant, orderID *string, role, uploader, name, contentType string, size int64, types map[string]string, max int64) (*UploadTicket, error) {
	ext, ok := types[contentType]
	if !ok {
		return nil, &domain.FieldError{Field: "content_type", Reason: "not an accepted file type"}
	}
	if size < 1 || size > max {
		return nil, &domain.FieldError{Field: "size_bytes", Reason: fmt.Sprintf("must be between 1 and %d bytes", max)}
	}
	id := uuid.NewString()
	scope := "uploads"
	if orderID != nil {
		scope = *orderID
	}
	key := fmt.Sprintf("%s/%s/%s/%s.%s", m.cfg.Prefix, *tenant, scope, id, ext)
	f := domain.MediaOrderFile{ID: id, TenantID: *tenant, OrderID: orderID, Role: role, ObjectKey: key, FileName: cleanFileName(name, ext), ContentType: contentType, SizeBytes: size, UploadedBy: uploader}
	if err := m.store.CreateMediaUploadFile(ctx, f); err != nil {
		return nil, err
	}
	url, err := m.objects.GeneratePresignedUploadURL(ctx, key, contentType, m.cfg.UploadTTL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrStorageUnavailable, err)
	}
	return &UploadTicket{FileID: id, UploadURL: url, Headers: map[string]string{"Content-Type": contentType}, ExpiresAt: time.Now().Add(m.cfg.UploadTTL).UTC()}, nil
}

// PresignInput gives a customer a short-lived URL to upload one product photo before filing the order.
func (m *MediaOrders) PresignInput(ctx context.Context, tenant, user, name, contentType string, size int64) (*UploadTicket, error) {
	return m.presign(ctx, &tenant, nil, domain.MediaRoleInput, "customer:"+user, name, contentType, size, domain.InputContentTypes, domain.MaxInputBytes)
}

// verify re-checks every upload against storage (HEAD): present, the declared type, within the size limit.
func (m *MediaOrders) verify(ctx context.Context, files []domain.MediaOrderFile, types map[string]string, max int64) (map[string]int64, error) {
	sizes := make(map[string]int64, len(files))
	for _, f := range files {
		if _, ok := types[f.ContentType]; !ok {
			return nil, domain.ErrFileInvalid
		}
		info, err := m.objects.HeadObject(ctx, f.ObjectKey)
		switch {
		case err != nil && storage.IsNotFound(err):
			return nil, domain.ErrFileInvalid
		case err != nil:
			return nil, fmt.Errorf("%w: %v", domain.ErrStorageUnavailable, err)
		case info.Size < 1 || info.Size > max || !strings.EqualFold(info.ContentType, f.ContentType):
			return nil, domain.ErrFileInvalid
		}
		sizes[f.ID] = info.Size
	}
	return sizes, nil
}

func uniqueIDs(ids []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if u, err := uuid.Parse(id); err != nil || u.String() != id {
			return nil, &domain.FieldError{Field: "file_ids", Reason: "must be canonical UUIDs"}
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// pendingInputs loads the caller's unattached uploads and verifies them; every id must be found.
func (m *MediaOrders) pendingInputs(ctx context.Context, tenant, orderID string, ids []string) (map[string]int64, error) {
	if len(ids) == 0 {
		return map[string]int64{}, nil
	}
	files, err := m.store.PendingMediaFiles(ctx, tenant, orderID, domain.MediaRoleInput, ids)
	if err != nil {
		return nil, err
	}
	if len(files) != len(ids) {
		return nil, domain.ErrFileInvalid
	}
	return m.verify(ctx, files, domain.InputContentTypes, domain.MaxInputBytes)
}

type SubmitInput struct {
	OrderType string          `json:"order_type"`
	Quantity  int             `json:"quantity"`
	Form      json.RawMessage `json:"form"`
	FileIDs   []string        `json:"file_ids"`
}

func requestHash(in SubmitInput, form json.RawMessage, ids []string) string {
	raw, _ := json.Marshal(struct {
		T string
		Q int
		F json.RawMessage
		I []string
	}{in.OrderType, in.Quantity, form, ids})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SubmitOrder files an order and charges its credit. The wallet and the order table are two systems, so the order of
// steps is what keeps them consistent: validate and verify first (nothing charged yet), charge idempotently by an order key
// derived from the idempotency key, insert; if the insert fails the charge is refunded. A repeated key replays the order.
func (m *MediaOrders) SubmitOrder(ctx context.Context, tenant, user, key string, in SubmitInput) (*domain.MediaOrder, bool, error) {
	if len(key) < 8 || len(key) > 128 {
		return nil, false, &domain.FieldError{Field: "Idempotency-Key", Reason: "must be 8 to 128 characters"}
	}
	unit := domain.MediaCreditPerUnit(in.OrderType)
	if unit == 0 {
		return nil, false, &domain.FieldError{Field: "order_type", Reason: "must be photo or video"}
	}
	if in.Quantity < 1 || in.Quantity > domain.MediaMaxQuantity(in.OrderType) {
		return nil, false, &domain.FieldError{Field: "quantity", Reason: fmt.Sprintf("must be between 1 and %d", domain.MediaMaxQuantity(in.OrderType))}
	}
	ids, err := uniqueIDs(in.FileIDs)
	if err != nil {
		return nil, false, err
	}
	if len(ids) < 1 || len(ids) > domain.MediaMaxInputs(in.OrderType) {
		return nil, false, &domain.FieldError{Field: "file_ids", Reason: fmt.Sprintf("between 1 and %d product photos are required", domain.MediaMaxInputs(in.OrderType))}
	}
	form, err := domain.ParseMediaForm(in.OrderType, in.Form)
	if err != nil {
		return nil, false, err
	}
	hash := requestHash(in, form, ids)
	if existing, err := m.store.FindMediaOrderByKey(ctx, tenant, key); err == nil {
		return replay(existing, hash)
	} else if !errors.Is(err, domain.ErrNotFound) {
		return nil, false, err
	}
	sizes, err := m.pendingInputs(ctx, tenant, "", ids)
	if err != nil {
		return nil, false, err
	}
	o := &domain.MediaOrder{ID: uuid.NewSHA1(mediaIDNamespace, []byte(tenant+":"+key)).String(), TenantID: tenant, CreatedBy: user,
		OrderType: in.OrderType, Quantity: in.Quantity, CreditAmount: unit * in.Quantity, Form: form, IdempotencyKey: key, RequestHash: hash}
	o.ConsumeKey = "media-order:" + o.ID
	reason := fmt.Sprintf("media order %s x%d", o.OrderType, o.Quantity)
	if err = m.wallet.ConsumeWallet(ctx, tenant, int64(o.CreditAmount), o.ConsumeKey, "customer:"+user, reason); err != nil {
		return nil, false, err
	}
	err = m.store.InsertMediaOrder(ctx, o, sizes)
	if errors.Is(err, repository.ErrMediaDuplicate) {
		// A concurrent twin with the same key won: it owns the charge (the wallet replayed ours), so nothing to refund.
		existing, gerr := m.store.FindMediaOrderByKey(ctx, tenant, key)
		if gerr != nil {
			return nil, false, gerr
		}
		return replay(existing, hash)
	}
	if err != nil {
		m.refundCharge(o, "order could not be saved")
		return nil, false, err
	}
	saved, err := m.store.FindMediaOrderByKey(ctx, tenant, key)
	return saved, false, err
}

func replay(existing *domain.MediaOrder, hash string) (*domain.MediaOrder, bool, error) {
	if existing.RequestHash != hash {
		return nil, false, domain.ErrIdempotencyConflict
	}
	return existing, true, nil
}

// refundCharge returns the credit of an order that was charged but never saved. If this fails too, the order key stays
// charged without an order; the customer's retry with the same key re-uses that charge and completes the order.
func (m *MediaOrders) refundCharge(o *domain.MediaOrder, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.wallet.RefundWallet(ctx, o.TenantID, o.ConsumeKey, int64(o.CreditAmount), "media-order-refund:"+o.ID, "system:media-orders", why); err != nil {
		m.log.Error("media order charge could not be refunded", "order_id", o.ID, "tenant_id", o.TenantID, "error", err)
	}
}

// finishRefund returns the credit of a cancelled/refunded order. A failure leaves refund_state 'pending' for the sweeper.
func (m *MediaOrders) finishRefund(o *domain.MediaOrder) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := m.wallet.RefundWallet(ctx, o.TenantID, o.ConsumeKey, int64(o.CreditAmount), "media-order-refund:"+o.ID, "system:media-orders", "media order "+o.Status)
	if err == nil {
		err = m.store.FinishMediaRefund(ctx, o.ID)
	}
	if err != nil {
		m.log.Error("media order refund pending", "order_id", o.ID, "error", err)
		return
	}
	state := domain.RefundDone
	o.RefundState = &state
}

func (m *MediaOrders) ListMine(ctx context.Context, tenant string, statuses []string, limit, offset int) ([]domain.MediaOrder, bool, error) {
	rows, err := m.store.ListMediaOrders(ctx, tenant, domain.MediaOrderFilter{TenantID: tenant, Statuses: statuses, Newest: true, Limit: limit + 1, Offset: offset})
	return page(rows, limit), len(rows) > limit, err
}

func page(rows []domain.MediaOrder, limit int) []domain.MediaOrder {
	if len(rows) > limit {
		return rows[:limit]
	}
	return rows
}

func (m *MediaOrders) GetMine(ctx context.Context, tenant, id string) (*domain.MediaOrder, error) {
	return m.store.GetMediaOrder(ctx, tenant, id)
}

type DownloadLink struct {
	URL       string
	FileName  string
	ExpiresAt time.Time
}

// Download authorizes (the order belongs to the tenant; results only once delivered) and signs a fresh GET URL.
// tenant == "" is the team.
func (m *MediaOrders) Download(ctx context.Context, tenant, orderID, fileID string) (*DownloadLink, error) {
	f, err := m.store.GetMediaFile(ctx, tenant, orderID, fileID)
	if err != nil {
		return nil, err
	}
	if f.Status == domain.FileStatusDeleted {
		return nil, domain.ErrFileExpired
	}
	if tenant != "" && f.Role == domain.MediaRoleResult {
		o, err := m.store.GetMediaOrder(ctx, tenant, orderID)
		if err != nil {
			return nil, err
		}
		if o.Status != domain.MediaStatusDelivered && o.Status != domain.MediaStatusRedoInProgress {
			return nil, domain.ErrForbidden
		}
	}
	url, err := m.objects.GeneratePresignedDownloadURL(ctx, f.ObjectKey, m.cfg.DownloadTTL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrStorageUnavailable, err)
	}
	return &DownloadLink{URL: url, FileName: f.FileName, ExpiresAt: time.Now().Add(m.cfg.DownloadTTL).UTC()}, nil
}

// Cancel returns an order that nobody picked up yet and its credit. Repeating it is safe (it finishes a pending refund).
func (m *MediaOrders) Cancel(ctx context.Context, tenant, user, id string) (*domain.MediaOrder, error) {
	o, err := m.store.BeginMediaRefund(ctx, tenant, id, []string{domain.MediaStatusNew}, domain.MediaStatusCancelled, "customer", user, "", m.cfg.RetentionDays)
	if errors.Is(err, domain.ErrStateConflict) {
		if o, err = m.store.GetMediaOrder(ctx, tenant, id); err != nil {
			return nil, err
		}
		if o.Status != domain.MediaStatusCancelled {
			return nil, domain.ErrStateConflict
		}
	} else if err != nil {
		return nil, err
	}
	if o.RefundState != nil && *o.RefundState == domain.RefundPending {
		m.finishRefund(o)
	}
	return o, nil
}

// Reply answers a needs-info request, optionally with more photos, and puts the order back in the team's queue.
func (m *MediaOrders) Reply(ctx context.Context, tenant, user, id, message string, fileIDs []string) (*domain.MediaOrder, error) {
	message, err := domain.ValidateMessage("message", message, 2000, true)
	if err != nil {
		return nil, err
	}
	ids, err := uniqueIDs(fileIDs)
	if err != nil {
		return nil, err
	}
	o, err := m.store.GetMediaOrder(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	have, err := m.store.CountMediaInputs(ctx, tenant, id)
	if err != nil {
		return nil, err
	}
	if have+len(ids) > domain.MediaMaxInputs(o.OrderType) {
		return nil, &domain.FieldError{Field: "file_ids", Reason: fmt.Sprintf("an order holds at most %d photos", domain.MediaMaxInputs(o.OrderType))}
	}
	sizes, err := m.pendingInputs(ctx, tenant, "", ids)
	if err != nil {
		return nil, err
	}
	return m.store.ReplyMediaInfo(ctx, tenant, id, user, message, sizes)
}

// RequestFix files the one objective-error fix of a delivered order (7 days from delivery).
func (m *MediaOrders) RequestFix(ctx context.Context, tenant, user, id, reason, note string, fileIDs []string) (*domain.MediaOrder, error) {
	if !domain.FixReasons[reason] {
		return nil, &domain.FieldError{Field: "reason", Reason: "must be one of product_shape_or_color, text_logo_wrong, image_defect, not_per_form, file_broken"}
	}
	note, err := domain.ValidateMessage("note", note, 2000, false)
	if err != nil {
		return nil, err
	}
	ids, err := uniqueIDs(fileIDs)
	if err != nil {
		return nil, err
	}
	if len(ids) > domain.MaxResultFiles {
		return nil, &domain.FieldError{Field: "file_ids", Reason: "too many files"}
	}
	return m.store.CreateMediaFix(ctx, tenant, id, user, reason, note, ids, m.cfg.FixWindow)
}

// ---- team ----

var openMediaStatuses = []string{domain.MediaStatusNew, domain.MediaStatusInProgress, domain.MediaStatusNeedsInfo, domain.MediaStatusRedoInProgress}

func (m *MediaOrders) TeamList(ctx context.Context, f domain.MediaOrderFilter) ([]domain.MediaOrder, bool, error) {
	limit := f.Limit
	f.Limit++
	rows, err := m.store.ListMediaOrders(ctx, "", f)
	return page(rows, limit), len(rows) > limit, err
}

func (m *MediaOrders) TeamGet(ctx context.Context, id string) (*domain.MediaOrder, error) {
	return m.store.GetMediaOrder(ctx, "", id)
}

func (m *MediaOrders) Claim(ctx context.Context, id, op string) (*domain.MediaOrder, error) {
	return m.store.ClaimMediaOrder(ctx, id, op)
}

func (m *MediaOrders) NeedsInfo(ctx context.Context, id, op, message string) (*domain.MediaOrder, error) {
	message, err := domain.ValidateMessage("message", message, 2000, true)
	if err != nil {
		return nil, err
	}
	return m.store.MediaNeedsInfo(ctx, id, op, message)
}

func (m *MediaOrders) ResultUpload(ctx context.Context, id, op, name, contentType string, size int64) (*UploadTicket, error) {
	o, err := m.store.GetMediaOrder(ctx, "", id)
	if err != nil {
		return nil, err
	}
	return m.presign(ctx, &o.TenantID, &o.ID, domain.MediaRoleResult, "operator:"+op, name, contentType, size, domain.ResultContentTypes(o.OrderType), domain.MaxResultBytes(o.OrderType))
}

func (m *MediaOrders) AttachResults(ctx context.Context, id, op string, fileIDs []string) (*domain.MediaOrder, error) {
	ids, err := uniqueIDs(fileIDs)
	if err != nil {
		return nil, err
	}
	if len(ids) < 1 || len(ids) > domain.MaxResultFiles {
		return nil, &domain.FieldError{Field: "file_ids", Reason: fmt.Sprintf("between 1 and %d files", domain.MaxResultFiles)}
	}
	o, err := m.store.GetMediaOrder(ctx, "", id)
	if err != nil {
		return nil, err
	}
	files, err := m.store.PendingMediaFiles(ctx, o.TenantID, o.ID, domain.MediaRoleResult, ids)
	if err != nil {
		return nil, err
	}
	if len(files) != len(ids) {
		return nil, domain.ErrFileInvalid
	}
	sizes, err := m.verify(ctx, files, domain.ResultContentTypes(o.OrderType), domain.MaxResultBytes(o.OrderType))
	if err != nil {
		return nil, err
	}
	return m.store.AttachMediaResults(ctx, id, op, sizes)
}

func (m *MediaOrders) Deliver(ctx context.Context, id, op, note string) (*domain.MediaOrder, error) {
	note, err := domain.ValidateMessage("note", note, 2000, false)
	if err != nil {
		return nil, err
	}
	return m.store.DeliverMediaOrder(ctx, id, op, note, m.cfg.RetentionDays)
}

func (m *MediaOrders) DecideFix(ctx context.Context, id, op string, accept bool, reason string) (*domain.MediaOrder, error) {
	reason, err := domain.ValidateMessage("reason", reason, 1000, !accept)
	if err != nil {
		return nil, err
	}
	return m.store.DecideMediaFix(ctx, id, op, accept, reason)
}

// Refund returns the credit of an order (team decision, reason required). Repeating it is safe.
func (m *MediaOrders) Refund(ctx context.Context, id, op, reason string) (*domain.MediaOrder, error) {
	reason, err := domain.ValidateMessage("reason", reason, 500, true)
	if err != nil {
		return nil, err
	}
	from := append(append([]string{}, openMediaStatuses...), domain.MediaStatusDelivered)
	o, err := m.store.BeginMediaRefund(ctx, "", id, from, domain.MediaStatusRefunded, "operator", op, reason, m.cfg.RetentionDays)
	if errors.Is(err, domain.ErrStateConflict) {
		if o, err = m.store.GetMediaOrder(ctx, "", id); err != nil {
			return nil, err
		}
		if o.Status != domain.MediaStatusRefunded {
			return nil, domain.ErrStateConflict
		}
	} else if err != nil {
		return nil, err
	}
	if o.RefundState != nil && *o.RefundState == domain.RefundPending {
		m.finishRefund(o)
	}
	return o, nil
}

// ---- retention sweeper ----

// Sweep finishes pending refunds, then deletes expired and orphaned files from storage. Both steps are idempotent, so a
// crash or a second replica only repeats work.
func (m *MediaOrders) Sweep(ctx context.Context) (refunds, files int, err error) {
	pending, err := m.store.PendingMediaRefunds(ctx, 20)
	if err != nil {
		return 0, 0, err
	}
	for i := range pending {
		m.finishRefund(&pending[i])
		if pending[i].RefundState != nil && *pending[i].RefundState == domain.RefundDone {
			refunds++
		}
	}
	due, err := m.store.MediaFilesToPurge(ctx, m.cfg.OrphanAfter, 100)
	if err != nil {
		return refunds, 0, err
	}
	for _, f := range due {
		if err = m.objects.DeleteObject(ctx, f.ObjectKey); err != nil {
			return refunds, files, err
		}
		if err = m.store.MarkMediaFileDeleted(ctx, f); err != nil {
			return refunds, files, err
		}
		files++
	}
	return refunds, files, nil
}
