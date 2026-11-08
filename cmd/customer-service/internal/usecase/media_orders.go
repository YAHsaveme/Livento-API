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
	BeginMediaIntent(ctx context.Context, o *domain.MediaOrder, actor string) (int, error)
	SetMediaIntentState(ctx context.Context, tenant, orderID string, attempt int, state string) (bool, error)
	StaleMediaIntents(ctx context.Context, olderThan time.Duration, limit int) ([]domain.MediaIntent, error)
	InsertMediaOrder(ctx context.Context, o *domain.MediaOrder, attempt int, proofs map[string]domain.MediaFileProof) error
	ListMediaOrders(ctx context.Context, tenant string, f domain.MediaOrderFilter) ([]domain.MediaOrder, error)
	GetMediaOrder(ctx context.Context, tenant, id string) (*domain.MediaOrder, error)
	GetMediaFile(ctx context.Context, tenant, orderID, fileID string) (*domain.MediaOrderFile, error)
	BeginMediaRefund(ctx context.Context, tenant, id string, from []string, to, kind, actor, reason string, purgeDays int) (*domain.MediaOrder, error)
	FinishMediaRefund(ctx context.Context, id string) error
	ReplyMediaInfo(ctx context.Context, tenant, id, user, message string, proofs map[string]domain.MediaFileProof) (*domain.MediaOrder, error)
	CountMediaInputs(ctx context.Context, tenant, id string) (int, error)
	CreateMediaFix(ctx context.Context, tenant, id, user, reason, note string, fileIDs []string, window time.Duration) (*domain.MediaOrder, error)
	ClaimMediaOrder(ctx context.Context, id, operator string) (*domain.MediaOrder, error)
	MediaNeedsInfo(ctx context.Context, id, operator, message string) (*domain.MediaOrder, error)
	AttachMediaResults(ctx context.Context, id, operator string, proofs map[string]domain.MediaFileProof) (*domain.MediaOrder, error)
	DeliverMediaOrder(ctx context.Context, id, operator, note string, purgeDays int) (*domain.MediaOrder, error)
	DecideMediaFix(ctx context.Context, id, operator string, accept bool, reason string) (*domain.MediaOrder, error)
	PendingMediaRefunds(ctx context.Context, limit int) ([]domain.MediaOrder, error)
	MediaPurgeCandidates(ctx context.Context, orphanAfter time.Duration, limit int) ([]domain.MediaOrderFile, error)
	ClaimMediaFile(ctx context.Context, f domain.MediaOrderFile, orphanAfter time.Duration) (bool, error)
	ReleaseMediaFile(ctx context.Context, f domain.MediaOrderFile) error
	MarkMediaFileDeleted(ctx context.Context, f domain.MediaOrderFile) error
}

// MediaObjects is the object storage (pkg/storage S3Client satisfies it).
type MediaObjects interface {
	GeneratePresignedUploadURLWithSize(ctx context.Context, objectKey, contentType string, size int64, lifetime time.Duration) (string, error)
	GeneratePresignedDownloadURL(ctx context.Context, objectKey string, lifetime time.Duration) (string, error)
	HeadObject(ctx context.Context, objectKey string) (storage.ObjectInfo, error)
	CopyObject(ctx context.Context, srcKey, dstKey string) error
	DeleteObject(ctx context.Context, objectKey string) error
}

// MediaWallet is the credit wallet (usage-service) as seen by this flow.
type MediaWallet interface {
	ConsumeWallet(ctx context.Context, tenantID string, amount int64, key, actor, reason string) error
	RefundWallet(ctx context.Context, tenantID, consumeKey string, amount int64, refundKey, actor, reason string) error
}

type MediaOrdersConfig struct {
	Enabled          bool
	Prefix           string        // object key prefix, no slashes at the ends
	RetentionDays    int           // files are deleted this many days after delivery / cancel / refund
	UploadTTL        time.Duration // presigned PUT lifetime
	DownloadTTL      time.Duration // presigned GET lifetime
	FixWindow        time.Duration // one objective-error fix may be requested this long after delivery
	OrphanAfter      time.Duration // an upload never attached to an order is deleted after this
	IntentStaleAfter time.Duration // an unfinished charge attempt is reconciled by the sweeper after this
}

func (c MediaOrdersConfig) withDefaults() MediaOrdersConfig {
	if c.Prefix == "" {
		c.Prefix = "media-orders"
	}
	if c.RetentionDays <= 0 {
		c.RetentionDays = 30
	}
	if c.UploadTTL <= 0 {
		c.UploadTTL = 10 * time.Minute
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
	if c.IntentStaleAfter <= 0 {
		c.IntentStaleAfter = 10 * time.Minute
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

func (m *MediaOrders) presign(ctx context.Context, tenant string, orderID *string, role, uploader, name, contentType string, size int64, types map[string]string, max int64) (*UploadTicket, error) {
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
		scope = *orderID + "/upload"
	}
	key := fmt.Sprintf("%s/%s/%s/%s.%s", m.cfg.Prefix, tenant, scope, id, ext)
	f := domain.MediaOrderFile{ID: id, TenantID: tenant, OrderID: orderID, Role: role, ObjectKey: key, FileName: cleanFileName(name, ext), ContentType: contentType, SizeBytes: size, UploadedBy: uploader}
	if err := m.store.CreateMediaUploadFile(ctx, f); err != nil {
		return nil, err
	}
	url, err := m.objects.GeneratePresignedUploadURLWithSize(ctx, key, contentType, size, m.cfg.UploadTTL)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrStorageUnavailable, err)
	}
	return &UploadTicket{FileID: id, UploadURL: url, Headers: map[string]string{"Content-Type": contentType}, ExpiresAt: time.Now().Add(m.cfg.UploadTTL).UTC()}, nil
}

// PresignInput gives a customer a short-lived URL to upload one product photo before filing the order.
func (m *MediaOrders) PresignInput(ctx context.Context, tenant, user, name, contentType string, size int64) (*UploadTicket, error) {
	return m.presign(ctx, tenant, nil, domain.MediaRoleInput, "customer:"+user, name, contentType, size, domain.InputContentTypes, domain.MaxInputBytes)
}

// seal turns each upload into an immutable object. The browser still holds a presigned PUT for the upload key until it
// expires and could overwrite the object after it was checked, so every file is validated (HEAD), copied server side to a
// final key nobody can write to, and validated again on the copy. Only the copy's key is stored. It returns the proofs to
// attach and the original upload keys (deleted once the order is committed).
func (m *MediaOrders) seal(ctx context.Context, tenant, orderID, dir string, files []domain.MediaOrderFile, types map[string]string, max int64) (map[string]domain.MediaFileProof, []string, error) {
	proofs := make(map[string]domain.MediaFileProof, len(files))
	sources := make([]string, 0, len(files))
	check := func(key, contentType string) (storage.ObjectInfo, error) {
		info, err := m.objects.HeadObject(ctx, key)
		switch {
		case err != nil && storage.IsNotFound(err):
			return info, domain.ErrFileInvalid
		case err != nil:
			return info, fmt.Errorf("%w: %v", domain.ErrStorageUnavailable, err)
		case info.Size < 1 || info.Size > max || !strings.EqualFold(info.ContentType, contentType):
			return info, domain.ErrFileInvalid
		}
		return info, nil
	}
	for _, f := range files {
		if _, ok := types[f.ContentType]; !ok {
			return nil, nil, domain.ErrFileInvalid
		}
		if _, err := check(f.ObjectKey, f.ContentType); err != nil {
			return nil, nil, err
		}
		final := fmt.Sprintf("%s/%s/%s/%s/%s%s", m.cfg.Prefix, tenant, orderID, dir, f.ID, path.Ext(f.ObjectKey))
		if err := m.objects.CopyObject(ctx, f.ObjectKey, final); err != nil {
			return nil, nil, fmt.Errorf("%w: %v", domain.ErrStorageUnavailable, err)
		}
		info, err := check(final, f.ContentType)
		if err != nil {
			return nil, nil, err
		}
		proofs[f.ID] = domain.MediaFileProof{Size: info.Size, ETag: info.ETag, FinalKey: final}
		sources = append(sources, f.ObjectKey)
	}
	return proofs, sources, nil
}

func (m *MediaOrders) deleteQuietly(keys []string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, k := range keys {
		if err := m.objects.DeleteObject(ctx, k); err != nil {
			m.log.Warn("media order object cleanup failed; the bucket's safety expiry will remove it", "key", k, "error", err)
		}
	}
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

// sealInputs loads the caller's unattached uploads and seals them; every id must be found.
func (m *MediaOrders) sealInputs(ctx context.Context, tenant, orderID string, ids []string) (map[string]domain.MediaFileProof, []string, error) {
	if len(ids) == 0 {
		return map[string]domain.MediaFileProof{}, nil, nil
	}
	files, err := m.store.PendingMediaFiles(ctx, tenant, "", domain.MediaRoleInput, ids)
	if err != nil {
		return nil, nil, err
	}
	if len(files) != len(ids) {
		return nil, nil, domain.ErrFileInvalid
	}
	return m.seal(ctx, tenant, orderID, "in", files, domain.InputContentTypes, domain.MaxInputBytes)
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

// SubmitOrder files an order and charges its credit. The wallet and the order table are two systems, so a durable intent
// row is written BEFORE the wallet is called: it records the attempt (wallet key media-order:<id>:<attempt>), and the order,
// its files and the intent's completion commit in one transaction. If the order cannot be saved the charge is refunded,
// unless the order turns out to exist (an ambiguous commit error is never refunded before looking). An attempt that is
// refunded is closed for good: a retry opens attempt+1 with a new wallet key and charges again. A crash between the wallet
// and the order leaves an open intent that the sweeper reconciles. A repeated key replays the order.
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
	o := &domain.MediaOrder{ID: uuid.NewSHA1(mediaIDNamespace, []byte(tenant+":"+key)).String(), TenantID: tenant, CreatedBy: user,
		OrderType: in.OrderType, Quantity: in.Quantity, CreditAmount: unit * in.Quantity, Form: form, IdempotencyKey: key, RequestHash: hash}
	proofs, sources, err := m.sealInputs(ctx, tenant, o.ID, ids)
	if err != nil {
		return nil, false, err
	}
	actor := "customer:" + user
	attempt, err := m.store.BeginMediaIntent(ctx, o, actor)
	if errors.Is(err, repository.ErrMediaDuplicate) {
		return m.replayByKey(ctx, tenant, key, hash)
	}
	if err != nil {
		return nil, false, err
	}
	o.ConsumeKey = domain.MediaConsumeKey(o.ID, attempt)
	reason := fmt.Sprintf("media order %s x%d", o.OrderType, o.Quantity)
	if err = m.wallet.ConsumeWallet(ctx, tenant, int64(o.CreditAmount), o.ConsumeKey, actor, reason); err != nil {
		if errors.Is(err, domain.ErrCreditInsufficient) || errors.Is(err, domain.ErrIdempotencyConflict) {
			// A definitive refusal: nothing was charged, so the attempt is closed. (An unreachable wallet is ambiguous and
			// leaves the intent open for the sweeper, which refunds idempotently if the charge did land.)
			m.closeIntent(tenant, o.ID, attempt, domain.IntentRefunded)
		}
		return nil, false, err
	}
	if _, err = m.store.SetMediaIntentState(ctx, tenant, o.ID, attempt, domain.IntentConsumed); err != nil {
		m.log.Warn("media order intent could not be marked consumed", "order_id", o.ID, "error", err)
	}
	err = m.store.InsertMediaOrder(ctx, o, attempt, proofs)
	if err == nil {
		m.deleteQuietly(sources)
		saved, gerr := m.store.FindMediaOrderByKey(ctx, tenant, key)
		return saved, false, gerr
	}
	if errors.Is(err, repository.ErrMediaDuplicate) {
		return m.replayByKey(ctx, tenant, key, hash) // a twin request won and owns the charge
	}
	// The insert failed. Before refunding, find out whether the order is there after all (an ambiguous commit error).
	existing, gerr := m.store.FindMediaOrderByKey(ctx, tenant, key)
	switch {
	case gerr == nil:
		m.closeIntent(tenant, o.ID, attempt, domain.IntentCompleted)
		return replay(existing, hash)
	case !errors.Is(gerr, domain.ErrNotFound):
		m.log.Error("media order state unknown; the sweeper reconciles the charge", "order_id", o.ID, "error", gerr)
		return nil, false, err
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if rerr := m.wallet.RefundWallet(rctx, tenant, o.ConsumeKey, int64(o.CreditAmount), domain.MediaRefundKey(o.ConsumeKey), "system:media-orders", "order could not be saved"); rerr != nil {
		m.log.Error("media order charge could not be refunded; the sweeper retries", "order_id", o.ID, "tenant_id", tenant, "error", rerr)
	} else {
		m.closeIntent(tenant, o.ID, attempt, domain.IntentRefunded)
		finals := make([]string, 0, len(proofs))
		for _, p := range proofs {
			finals = append(finals, p.FinalKey)
		}
		m.deleteQuietly(finals)
	}
	return nil, false, err
}

func (m *MediaOrders) closeIntent(tenant, orderID string, attempt int, state string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := m.store.SetMediaIntentState(ctx, tenant, orderID, attempt, state); err != nil {
		m.log.Error("media order intent could not be closed; the sweeper retries", "order_id", orderID, "state", state, "error", err)
	}
}

func (m *MediaOrders) replayByKey(ctx context.Context, tenant, key, hash string) (*domain.MediaOrder, bool, error) {
	existing, err := m.store.FindMediaOrderByKey(ctx, tenant, key)
	if err != nil {
		return nil, false, err
	}
	return replay(existing, hash)
}

func replay(existing *domain.MediaOrder, hash string) (*domain.MediaOrder, bool, error) {
	if existing.RequestHash != hash {
		return nil, false, domain.ErrIdempotencyConflict
	}
	return existing, true, nil
}

// finishRefund returns the credit of a cancelled/refunded order. A failure leaves refund_state 'pending' for the sweeper.
func (m *MediaOrders) finishRefund(o *domain.MediaOrder) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := m.wallet.RefundWallet(ctx, o.TenantID, o.ConsumeKey, int64(o.CreditAmount), domain.MediaRefundKey(o.ConsumeKey), "system:media-orders", "media order "+o.Status)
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

// Download authorizes (the order belongs to the tenant; a result only once it was delivered, which the repository enforces)
// and signs a fresh GET URL. tenant == "" is the team.
func (m *MediaOrders) Download(ctx context.Context, tenant, orderID, fileID string) (*DownloadLink, error) {
	f, err := m.store.GetMediaFile(ctx, tenant, orderID, fileID)
	if err != nil {
		return nil, err
	}
	if f.Status == domain.FileStatusDeleted || f.Status == domain.FileStatusDeleting {
		return nil, domain.ErrFileExpired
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
	proofs, sources, err := m.sealInputs(ctx, tenant, id, ids)
	if err != nil {
		return nil, err
	}
	o, err = m.store.ReplyMediaInfo(ctx, tenant, id, user, message, proofs)
	if err == nil {
		m.deleteQuietly(sources)
	}
	return o, err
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
	return m.presign(ctx, o.TenantID, &o.ID, domain.MediaRoleResult, "operator:"+op, name, contentType, size, domain.ResultContentTypes(o.OrderType), domain.MaxResultBytes(o.OrderType))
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
	proofs, sources, err := m.seal(ctx, o.TenantID, o.ID, "out", files, domain.ResultContentTypes(o.OrderType), domain.MaxResultBytes(o.OrderType))
	if err != nil {
		return nil, err
	}
	o, err = m.store.AttachMediaResults(ctx, id, op, proofs)
	if err == nil {
		m.deleteQuietly(sources)
	}
	return o, err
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

// ---- sweeper ----

// Sweep reconciles unfinished charge attempts, finishes pending refunds, then deletes expired and orphaned files. Every step
// is idempotent, so a crash or a second replica only repeats work, and one failing item never aborts the batch.
func (m *MediaOrders) Sweep(ctx context.Context) (refunds, files int, err error) {
	stale, err := m.store.StaleMediaIntents(ctx, m.cfg.IntentStaleAfter, 20)
	if err != nil {
		return 0, 0, err
	}
	for _, i := range stale {
		if m.reconcileIntent(ctx, i) {
			refunds++
		}
	}
	pending, err := m.store.PendingMediaRefunds(ctx, 20)
	if err != nil {
		return refunds, 0, err
	}
	for i := range pending {
		m.finishRefund(&pending[i])
		if pending[i].RefundState != nil && *pending[i].RefundState == domain.RefundDone {
			refunds++
		}
	}
	due, err := m.store.MediaPurgeCandidates(ctx, m.cfg.OrphanAfter, 100)
	if err != nil {
		return refunds, 0, err
	}
	for _, f := range due {
		if m.purgeFile(ctx, f) {
			files++
		}
	}
	return refunds, files, nil
}

// reconcileIntent settles an attempt that nobody finished: if its order exists the attempt completed, otherwise the charge
// (if it landed at all) is refunded and the attempt closed. It reports whether a refund was settled.
func (m *MediaOrders) reconcileIntent(ctx context.Context, i domain.MediaIntent) bool {
	o, err := m.store.GetMediaOrder(ctx, "", i.OrderID)
	if err == nil && o.ConsumeKey == i.ConsumeKey {
		_, _ = m.store.SetMediaIntentState(ctx, i.TenantID, i.OrderID, i.Attempt, domain.IntentCompleted)
		return false
	}
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		m.log.Error("media order intent could not be checked", "order_id", i.OrderID, "error", err)
		return false
	}
	rerr := m.wallet.RefundWallet(ctx, i.TenantID, i.ConsumeKey, int64(i.Amount), domain.MediaRefundKey(i.ConsumeKey), "system:media-orders", "unfinished media order")
	// "No such consumption" means the wallet was never charged: nothing to return, the attempt is simply closed.
	if rerr != nil && !errors.Is(rerr, domain.ErrNotFound) {
		m.log.Error("media order intent refund pending", "order_id", i.OrderID, "error", rerr)
		return false
	}
	m.closeIntent(i.TenantID, i.OrderID, i.Attempt, domain.IntentRefunded)
	return rerr == nil
}

// purgeFile claims one file atomically, deletes its object and records it. The claim re-checks the reason the file was
// proposed for, so an upload attached to an order meanwhile, or an order whose retention a fix acceptance cleared, is left alone.
func (m *MediaOrders) purgeFile(ctx context.Context, f domain.MediaOrderFile) bool {
	claimed, err := m.store.ClaimMediaFile(ctx, f, m.cfg.OrphanAfter)
	if err != nil || !claimed {
		if err != nil {
			m.log.Error("media file claim failed", "file_id", f.ID, "error", err)
		}
		return false
	}
	if err := m.objects.DeleteObject(ctx, f.ObjectKey); err != nil {
		m.log.Error("media file delete failed; released for the next pass", "file_id", f.ID, "error", err)
		if rerr := m.store.ReleaseMediaFile(ctx, f); rerr != nil {
			m.log.Error("media file claim could not be released", "file_id", f.ID, "error", rerr)
		}
		return false
	}
	if err := m.store.MarkMediaFileDeleted(ctx, f); err != nil {
		m.log.Error("media file deletion could not be recorded", "file_id", f.ID, "error", err)
		return false
	}
	return true
}
