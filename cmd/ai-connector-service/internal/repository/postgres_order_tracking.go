package repository

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// "Chốt qua comment" store (migration 000097). Every statement filters by tenant_id and runs in a transaction that
// sets app.current_tenant, so it works for the owning service role (RLS ENABLE, not FORCE) and for a tenant-scoped
// non-owner role alike. No comment text, name or author id is ever written.

const (
	orderRetention  = 90 * 24 * time.Hour
	orderDrainAfter = 24 * time.Hour
	// When the session ended: actual_end_at, or the last update of a final session that never recorded one.
	// KEEP IN SYNC with the same expression in order_tracking_sweep_v1 (migrations/000097_order_comment_tracking.up.sql).
	orderSessionEndedAtSQL = `COALESCE(ss.actual_end_at, CASE WHEN ss.status IN ('ended', 'failed', 'canceled') THEN ss.updated_at END)`
)

type postgresOrderTrackingRepo struct{ db *pgxpool.Pool }

func NewPostgresOrderTrackingRepository(db *pgxpool.Pool) domain.OrderTrackingRepository {
	return &postgresOrderTrackingRepo{db: db}
}

var orderAuthorIDShape = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// orderCloserIdentity cleans the best-effort identity to what order_intent_closers accepts. An id that is empty,
// a pseudonym or malformed makes the closer "hidden": no id, no name is kept for it (DB check: hidden = no id).
func orderCloserIdentity(rec domain.OrderIntentRecord) (authorID, authorName, commentURL *string) {
	if !rec.Hidden && orderAuthorIDShape.MatchString(rec.AuthorID) {
		authorID = &rec.AuthorID
		name := strings.TrimSpace(strings.ToValidUTF8(rec.AuthorName, ""))
		if r := []rune(name); len(r) > 256 {
			name = string(r[:256])
		}
		if name != "" && utf8.ValidString(name) {
			authorName = &name
		}
	}
	if u, err := url.Parse(strings.TrimSpace(rec.CommentURL)); err == nil && u.Scheme == "https" && len(rec.CommentURL) <= 1024 &&
		(u.Host == "www.facebook.com" || u.Host == "facebook.com") {
		raw := u.String()
		commentURL = &raw
	}
	return authorID, authorName, commentURL
}

const orderCloserTextMax = 500

// orderCloserText is the viewer's comment as shown next to a closer row: valid UTF-8, whitespace collapsed to
// single spaces, capped at the column size. Nil when nothing is left.
func orderCloserText(raw string) *string {
	text := strings.Join(strings.Fields(strings.ToValidUTF8(raw, "")), " ")
	if r := []rune(text); len(r) > orderCloserTextMax {
		text = string(r[:orderCloserTextMax])
	}
	if text == "" {
		return nil
	}
	return &text
}

// orderCloserVideoOffset keeps the video time inside the column's check (0..48 h); anything else is stored as NULL so
// a bad value never fails the closer row. On a re-close the newest comment's time replaces the old one with the rest
// of the row (closed_at moves the same way); an unknown time clears it rather than pairing a stale time with a new
// comment.
func orderCloserVideoOffset(seconds *int) *int {
	if seconds == nil || *seconds < 0 || *seconds > 48*60*60 {
		return nil
	}
	return seconds
}

// upsertOrderCloser runs in a savepoint: a failure here (for example the 000118/000119 columns not migrated yet) rolls
// back only the closer row, never the count.
func upsertOrderCloser(ctx context.Context, tx pgx.Tx, rec domain.OrderIntentRecord, quantity int, expiresAt time.Time) error {
	authorID, authorName, commentURL := orderCloserIdentity(rec)
	commentText := orderCloserText(rec.CommentText)
	key := "s:" + rec.SourceHash
	if authorID != nil {
		key = "a:" + *authorID
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	_, err = sp.Exec(ctx, `
		INSERT INTO order_intent_closers (tenant_id, session_id, code_id, closer_key, platform, author_id, author_name,
			author_hidden, quantity, comment_url, comment_text, video_offset_seconds, closed_at, expires_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (tenant_id, session_id, code_id, closer_key) DO UPDATE SET
			quantity = EXCLUDED.quantity,
			author_name = COALESCE(EXCLUDED.author_name, order_intent_closers.author_name),
			comment_url = COALESCE(EXCLUDED.comment_url, order_intent_closers.comment_url),
			comment_text = COALESCE(EXCLUDED.comment_text, order_intent_closers.comment_text),
			video_offset_seconds = EXCLUDED.video_offset_seconds,
			closed_at = EXCLUDED.closed_at, updated_at = now()`,
		rec.TenantID, rec.SessionID, rec.CodeID, key, rec.Platform, authorID, authorName, authorID == nil, quantity,
		commentURL, commentText, orderCloserVideoOffset(rec.VideoOffsetSeconds), rec.OccurredAt, expiresAt)
	if err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	return sp.Commit(ctx)
}

func (r *postgresOrderTrackingRepo) beginTenant(ctx context.Context, tenantID string) (pgx.Tx, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	// Transaction-local bounds: a held settings lock or a slow statement fails fast instead of piling up.
	if _, err := tx.Exec(ctx, `SELECT set_config('app.current_tenant', $1, true), set_config('lock_timeout', '2s', true),
		set_config('statement_timeout', '5s', true)`, tenantID); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func (r *postgresOrderTrackingRepo) LoadOrderIngestConfig(ctx context.Context, tenantID, sessionID string) (domain.OrderTrackingIngestConfig, error) {
	var out domain.OrderTrackingIngestConfig
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return out, fmt.Errorf("order tracking config: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only
	rows, err := tx.Query(ctx, `
		SELECT st.enabled AND st.secret IS NOT NULL AND st.expires_at > now(), c.id::text, c.code, c.accepting
		FROM session_order_settings st
		LEFT JOIN session_order_codes c ON c.tenant_id = st.tenant_id AND c.session_id = st.session_id
		WHERE st.tenant_id = $1::uuid AND st.session_id = $2::uuid`, tenantID, sessionID)
	if err != nil {
		return out, fmt.Errorf("order tracking config: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var enabled *bool
		var id, code *string
		var accepting *bool
		if err := rows.Scan(&enabled, &id, &code, &accepting); err != nil {
			return out, fmt.Errorf("order tracking config: %w", err)
		}
		out.Enabled = enabled != nil && *enabled
		if id != nil && code != nil && accepting != nil {
			out.Codes = append(out.Codes, domain.OrderCode{ID: *id, Code: *code, Accepting: *accepting})
		}
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("order tracking config: %w", err)
	}
	return out, nil
}

// parseLevelStatus maps a stored status back to what the parser said, to tell a redelivery from a conflict.
// needs_review/quantity_changed is what rows written before "latest quantity wins" look like.
func parseLevelStatus(status, reason string) domain.OrderIntentStatus {
	s := domain.OrderIntentStatus(status)
	if s == domain.OrderIntentRepeat || (s == domain.OrderIntentNeedsReview && reason == "quantity_changed") {
		return domain.OrderIntentRecorded
	}
	return s
}

// RecordOrderIntent is the single ingest transaction: lock the session settings, dedupe by source, decide
// recorded/repeat through the person claim (another quantity from the same person replaces the old one), insert
// the result, update stats, bump the watermark and purge claims of this tenant's sessions that ended more than
// 24 h ago.
func (r *postgresOrderTrackingRepo) RecordOrderIntent(ctx context.Context, rec domain.OrderIntentRecord) (domain.OrderIntentOutcome, error) {
	now := time.Now().UTC()
	tx, err := r.beginTenant(ctx, rec.TenantID)
	if err != nil {
		return domain.OrderIntentOutcome{}, fmt.Errorf("order intent: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	var enabled bool
	var secret []byte
	var startedAt, expiresAt, endedAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT st.enabled, st.secret, st.tracking_started_at, st.expires_at, `+orderSessionEndedAtSQL+`
		FROM session_order_settings st
		JOIN stream_sessions ss ON ss.tenant_id = st.tenant_id AND ss.id = st.session_id
		WHERE st.tenant_id = $1::uuid AND st.session_id = $2::uuid
		FOR UPDATE OF st`, rec.TenantID, rec.SessionID).Scan(&enabled, &secret, &startedAt, &expiresAt, &endedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.OrderIntentOutcome{Skipped: "not_configured"}, nil
	}
	if err != nil {
		return domain.OrderIntentOutcome{}, fmt.Errorf("order intent settings: %w", err)
	}
	switch {
	case !enabled:
		return domain.OrderIntentOutcome{Skipped: "disabled"}, nil
	case len(secret) == 0 || startedAt == nil || expiresAt == nil:
		return domain.OrderIntentOutcome{Skipped: "not_started"}, nil
	case !now.Before(*expiresAt):
		return domain.OrderIntentOutcome{Skipped: "expired"}, nil
	case rec.OccurredAt.Before(*startedAt):
		return domain.OrderIntentOutcome{Skipped: "before_tracking"}, nil
	case endedAt != nil && rec.OccurredAt.After(*endedAt):
		return domain.OrderIntentOutcome{Skipped: "after_session_end"}, nil
	case endedAt != nil && now.After(endedAt.Add(orderDrainAfter)):
		return domain.OrderIntentOutcome{Skipped: "drain_window_closed"}, nil
	}

	var storedStatus, storedCode, storedReason string
	var storedQty int
	err = tx.QueryRow(ctx, `
		SELECT status, COALESCE(code_id::text, ''), quantity, reason FROM order_intent_results
		WHERE tenant_id = $1::uuid AND session_id = $2::uuid AND source_hash = $3`,
		rec.TenantID, rec.SessionID, rec.SourceHash).Scan(&storedStatus, &storedCode, &storedQty, &storedReason)
	if err == nil {
		recordedBefore := storedStatus == string(domain.OrderIntentRecorded) || storedStatus == string(domain.OrderIntentRepeat)
		same := parseLevelStatus(storedStatus, storedReason) == rec.Status && storedCode == rec.CodeID &&
			!(recordedBefore && rec.Status == domain.OrderIntentRecorded && storedQty != rec.Quantity)
		if same {
			return domain.OrderIntentOutcome{Status: domain.OrderIntentStatus(storedStatus), Duplicate: true}, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE session_order_settings SET source_conflicts = source_conflicts + 1, updated_at = now()
			WHERE tenant_id = $1::uuid AND session_id = $2::uuid`, rec.TenantID, rec.SessionID); err != nil {
			return domain.OrderIntentOutcome{}, fmt.Errorf("order intent conflict: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return domain.OrderIntentOutcome{}, fmt.Errorf("order intent conflict: %w", err)
		}
		return domain.OrderIntentOutcome{Status: domain.OrderIntentStatus(storedStatus), Conflict: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.OrderIntentOutcome{}, fmt.Errorf("order intent source: %w", err)
	}

	status, quantity, reason := rec.Status, rec.Quantity, rec.Reason
	identity := "known"
	if rec.Hidden {
		identity = "hidden"
	}
	if status != domain.OrderIntentRecorded {
		quantity = 0
	}
	newCodePerson, newSessionPerson := false, false
	quantityDelta := quantity // what this comment adds to recorded_quantity; negative when the person lowers their number
	if status == domain.OrderIntentRecorded && !rec.Hidden {
		key := domain.OrderActorKey(secret, rec.Platform, rec.AccountID, rec.AuthorID)
		var claimed int
		err := tx.QueryRow(ctx, `SELECT quantity FROM order_intent_claims
			WHERE tenant_id = $1::uuid AND session_id = $2::uuid AND actor_key = $3 AND code_id = $4::uuid`,
			rec.TenantID, rec.SessionID, key, rec.CodeID).Scan(&claimed)
		switch {
		case err == nil && claimed == quantity:
			status, reason = domain.OrderIntentRepeat, "repeat"
		case err == nil:
			// Latest quantity wins. The settings row lock above serializes the session, so no other comment can
			// move this claim between the read and the update.
			if _, err := tx.Exec(ctx, `UPDATE order_intent_claims SET quantity = $5
				WHERE tenant_id = $1::uuid AND session_id = $2::uuid AND actor_key = $3 AND code_id = $4::uuid`,
				rec.TenantID, rec.SessionID, key, rec.CodeID, quantity); err != nil {
				return domain.OrderIntentOutcome{}, fmt.Errorf("order intent claim update: %w", err)
			}
			reason, quantityDelta = "quantity_updated", quantity-claimed
		case errors.Is(err, pgx.ErrNoRows):
			var seen bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM order_intent_claims
				WHERE tenant_id = $1::uuid AND session_id = $2::uuid AND actor_key = $3)`,
				rec.TenantID, rec.SessionID, key).Scan(&seen); err != nil {
				return domain.OrderIntentOutcome{}, fmt.Errorf("order intent person: %w", err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO order_intent_claims (tenant_id, session_id, actor_key, code_id, quantity)
				VALUES ($1::uuid, $2::uuid, $3, $4::uuid, $5)`, rec.TenantID, rec.SessionID, key, rec.CodeID, quantity); err != nil {
				return domain.OrderIntentOutcome{}, fmt.Errorf("order intent claim: %w", err)
			}
			newCodePerson, newSessionPerson = true, !seen
		default:
			return domain.OrderIntentOutcome{}, fmt.Errorf("order intent claim: %w", err)
		}
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO order_intent_results (tenant_id, session_id, source_hash, code_id, status, quantity, identity_mode, reason, occurred_at, expires_at)
		VALUES ($1::uuid, $2::uuid, $3, NULLIF($4, '')::uuid, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (tenant_id, session_id, source_hash) DO NOTHING`,
		rec.TenantID, rec.SessionID, rec.SourceHash, rec.CodeID, string(status), quantity, identity, reason, rec.OccurredAt, *expiresAt)
	if err != nil {
		return domain.OrderIntentOutcome{}, fmt.Errorf("order intent result: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return domain.OrderIntentOutcome{Status: status, Duplicate: true}, nil
	}
	// A repeat (same person, same quantity) changes nothing; a new closing or a changed quantity records who.
	var closerErr error
	if status == domain.OrderIntentRecorded {
		closerErr = upsertOrderCloser(ctx, tx, rec, quantity, now.Add(orderRetention))
	}

	var d struct{ comments, qty, people, sessionPeople, hidden, info, review int }
	switch status {
	case domain.OrderIntentRecorded:
		d.comments, d.qty = 1, quantityDelta
		if newCodePerson {
			d.people = 1
		}
		if newSessionPerson {
			d.sessionPeople = 1
		}
		if rec.Hidden {
			d.hidden = 1
		}
	case domain.OrderIntentNeedsInfo:
		d.info = 1
	case domain.OrderIntentNeedsReview:
		d.review = 1
	}
	if d != (struct{ comments, qty, people, sessionPeople, hidden, info, review int }{}) {
		if rec.CodeID != "" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO order_intent_stats (tenant_id, session_id, code_id, recorded_comments, recorded_quantity, known_people, hidden_comments, needs_info, needs_review)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4, GREATEST($5::int, 0), $6, $7, $8, $9)
				ON CONFLICT (tenant_id, session_id, code_id) WHERE code_id IS NOT NULL DO UPDATE SET
					recorded_comments = order_intent_stats.recorded_comments + EXCLUDED.recorded_comments,
					recorded_quantity = order_intent_stats.recorded_quantity + $5::int,
					known_people = order_intent_stats.known_people + EXCLUDED.known_people,
					hidden_comments = order_intent_stats.hidden_comments + EXCLUDED.hidden_comments,
					needs_info = order_intent_stats.needs_info + EXCLUDED.needs_info,
					needs_review = order_intent_stats.needs_review + EXCLUDED.needs_review,
					updated_at = now()`,
				rec.TenantID, rec.SessionID, rec.CodeID, d.comments, d.qty, d.people, d.hidden, d.info, d.review); err != nil {
				return domain.OrderIntentOutcome{}, fmt.Errorf("order intent code stats: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO order_intent_stats (tenant_id, session_id, code_id, recorded_comments, recorded_quantity, known_people, hidden_comments, needs_info, needs_review)
			VALUES ($1::uuid, $2::uuid, NULL, $3, GREATEST($4::int, 0), $5, $6, $7, $8)
			ON CONFLICT (tenant_id, session_id) WHERE code_id IS NULL DO UPDATE SET
				recorded_comments = order_intent_stats.recorded_comments + EXCLUDED.recorded_comments,
				recorded_quantity = order_intent_stats.recorded_quantity + $4::int,
				known_people = order_intent_stats.known_people + EXCLUDED.known_people,
				hidden_comments = order_intent_stats.hidden_comments + EXCLUDED.hidden_comments,
				needs_info = order_intent_stats.needs_info + EXCLUDED.needs_info,
				needs_review = order_intent_stats.needs_review + EXCLUDED.needs_review,
				updated_at = now()`,
			rec.TenantID, rec.SessionID, d.comments, d.qty, d.sessionPeople, d.hidden, d.info, d.review); err != nil {
			return domain.OrderIntentOutcome{}, fmt.Errorf("order intent session stats: %w", err)
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE session_order_settings SET watermark = watermark + 1,
			last_recorded_at = CASE WHEN $3::boolean THEN now() ELSE last_recorded_at END, updated_at = now()
		WHERE tenant_id = $1::uuid AND session_id = $2::uuid`,
		rec.TenantID, rec.SessionID, status == domain.OrderIntentRecorded); err != nil {
		return domain.OrderIntentOutcome{}, fmt.Errorf("order intent watermark: %w", err)
	}
	// TTL: person keys of this tenant's sessions that ended more than 24 h ago (the frozen counts stay in stats).
	if _, err := tx.Exec(ctx, `
		DELETE FROM order_intent_claims c USING stream_sessions ss
		WHERE c.tenant_id = $1::uuid AND ss.tenant_id = c.tenant_id AND ss.id = c.session_id
			AND `+orderSessionEndedAtSQL+` < $2`, rec.TenantID, now.Add(-orderDrainAfter)); err != nil {
		return domain.OrderIntentOutcome{}, fmt.Errorf("order intent claim cleanup: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.OrderIntentOutcome{}, fmt.Errorf("order intent commit: %w", err)
	}
	return domain.OrderIntentOutcome{Status: status, CloserErr: closerErr}, nil
}

func (r *postgresOrderTrackingRepo) GetOrderSettings(ctx context.Context, tenantID, sessionID string, _ time.Time) (domain.OrderSettingsView, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only
	return readOrderSettings(ctx, tx, tenantID, sessionID)
}

func readOrderSettings(ctx context.Context, tx pgx.Tx, tenantID, sessionID string) (domain.OrderSettingsView, error) {
	view := domain.OrderSettingsView{Codes: []domain.OrderSettingsCode{}, Products: []domain.OrderSettingsProduct{}}
	var enabled *bool
	err := tx.QueryRow(ctx, `
		SELECT ss.status, st.enabled, st.tracking_started_at, st.expires_at
		FROM stream_sessions ss
		LEFT JOIN session_order_settings st ON st.tenant_id = ss.tenant_id AND st.session_id = ss.id
		WHERE ss.tenant_id = $1::uuid AND ss.id = $2::uuid`, tenantID, sessionID).
		Scan(&view.SessionStatus, &enabled, &view.TrackingStartedAt, &view.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return view, domain.ErrOrderTrackingSessionNotFound
	}
	if err != nil {
		return view, fmt.Errorf("order settings session: %w", err)
	}
	view.Enabled = enabled != nil && *enabled
	view.Editable = domain.OrderSettingsEditable(view.SessionStatus)
	rows, err := tx.Query(ctx, `
		SELECT sp.id::text, sp.product_id::text, p.name, c.code, c.accepting
		FROM stream_session_products sp
		JOIN product_catalog_items p ON p.tenant_id = sp.tenant_id AND p.id = sp.product_id
		LEFT JOIN session_order_codes c ON c.tenant_id = sp.tenant_id AND c.session_id = sp.session_id AND c.session_product_id = sp.id
		WHERE sp.tenant_id = $1::uuid AND sp.session_id = $2::uuid
		ORDER BY sp.display_order, sp.created_at, sp.id`, tenantID, sessionID)
	if err != nil {
		return view, fmt.Errorf("order settings products: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p domain.OrderSettingsProduct
		var code *string
		var accepting *bool
		if err := rows.Scan(&p.SessionProductID, &p.ProductID, &p.ProductName, &code, &accepting); err != nil {
			return view, fmt.Errorf("order settings products: %w", err)
		}
		view.Products = append(view.Products, p)
		if code != nil && accepting != nil {
			view.Codes = append(view.Codes, domain.OrderSettingsCode{
				SessionProductID: p.SessionProductID, ProductID: p.ProductID, ProductName: p.ProductName, Code: *code, Accepting: *accepting,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return view, fmt.Errorf("order settings products: %w", err)
	}
	return view, nil
}

type orderCodeRow struct {
	productID string
	code      string
	accepting bool
}

// PutOrderSettings replaces the session's codes (pre-live) or only toggles enabled/accepting (live/paused). The
// input is already validated (format, uniqueness, count) by the usecase.
func (r *postgresOrderTrackingRepo) PutOrderSettings(ctx context.Context, tenantID, sessionID string, input domain.OrderSettingsInput, now time.Time) (domain.OrderSettingsView, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM stream_sessions WHERE tenant_id = $1::uuid AND id = $2::uuid`, tenantID, sessionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.OrderSettingsView{}, domain.ErrOrderTrackingSessionNotFound
	}
	if err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings session: %w", err)
	}
	editable, running := domain.OrderSettingsEditable(status), domain.OrderSessionRunning(status)
	if !editable && !running {
		return domain.OrderSettingsView{}, domain.ErrOrderTrackingLocked
	}
	if _, err := tx.Exec(ctx, `INSERT INTO session_order_settings (tenant_id, session_id) VALUES ($1::uuid, $2::uuid)
		ON CONFLICT (session_id) DO NOTHING`, tenantID, sessionID); err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings create: %w", err)
	}
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT enabled FROM session_order_settings WHERE tenant_id = $1::uuid AND session_id = $2::uuid FOR UPDATE`,
		tenantID, sessionID).Scan(&locked); err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings lock: %w", err)
	}

	// Resolve every item to a product of THIS session.
	products := map[string]string{}  // session_product_id -> product_id
	byProduct := map[string]string{} // product_id -> session_product_id
	rows, err := tx.Query(ctx, `SELECT id::text, product_id::text FROM stream_session_products WHERE tenant_id = $1::uuid AND session_id = $2::uuid`, tenantID, sessionID)
	if err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings products: %w", err)
	}
	for rows.Next() {
		var id, product string
		if err := rows.Scan(&id, &product); err != nil {
			rows.Close()
			return domain.OrderSettingsView{}, fmt.Errorf("order settings products: %w", err)
		}
		products[id], byProduct[product] = product, id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings products: %w", err)
	}
	want := map[string]orderCodeRow{}
	for _, item := range input.Codes {
		id := item.SessionProductID
		if id == "" {
			id = byProduct[item.ProductID]
		}
		product, ok := products[id]
		if !ok || (item.ProductID != "" && item.ProductID != product) {
			return domain.OrderSettingsView{}, fmt.Errorf("%w: Sản phẩm không thuộc phiên live này.", domain.ErrOrderTrackingValidation)
		}
		if _, dup := want[id]; dup {
			return domain.OrderSettingsView{}, fmt.Errorf("%w: Mỗi sản phẩm chỉ có một mã chốt.", domain.ErrOrderTrackingValidation)
		}
		accepting := item.Accepting == nil || *item.Accepting
		want[id] = orderCodeRow{productID: product, code: item.Code, accepting: accepting}
	}

	have := map[string]orderCodeRow{}
	rows, err = tx.Query(ctx, `SELECT session_product_id::text, product_id::text, code, accepting FROM session_order_codes
		WHERE tenant_id = $1::uuid AND session_id = $2::uuid`, tenantID, sessionID)
	if err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings codes: %w", err)
	}
	for rows.Next() {
		var id string
		var row orderCodeRow
		if err := rows.Scan(&id, &row.productID, &row.code, &row.accepting); err != nil {
			rows.Close()
			return domain.OrderSettingsView{}, fmt.Errorf("order settings codes: %w", err)
		}
		have[id] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings codes: %w", err)
	}
	sameCodes := len(want) == len(have)
	for id, w := range want {
		if h, ok := have[id]; !ok || h.code != w.code {
			sameCodes = false
		}
	}

	if !sameCodes {
		if !editable {
			return domain.OrderSettingsView{}, domain.ErrOrderTrackingLocked
		}
		// Codes are only replaced before any comment was recorded against them.
		var hasResults bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM order_intent_results WHERE tenant_id = $1::uuid AND session_id = $2::uuid)`,
			tenantID, sessionID).Scan(&hasResults); err != nil {
			return domain.OrderSettingsView{}, fmt.Errorf("order settings results: %w", err)
		}
		if hasResults {
			return domain.OrderSettingsView{}, domain.ErrOrderTrackingLocked
		}
		if _, err := tx.Exec(ctx, `DELETE FROM session_order_codes WHERE tenant_id = $1::uuid AND session_id = $2::uuid`, tenantID, sessionID); err != nil {
			return domain.OrderSettingsView{}, fmt.Errorf("order settings replace: %w", err)
		}
		for id, w := range want {
			if _, err := tx.Exec(ctx, `INSERT INTO session_order_codes (tenant_id, session_id, session_product_id, product_id, code, accepting)
				VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid, $5, $6)`, tenantID, sessionID, id, w.productID, w.code, w.accepting); err != nil {
				return domain.OrderSettingsView{}, fmt.Errorf("order settings insert: %w", err)
			}
		}
	} else {
		for id, w := range want {
			if have[id].accepting == w.accepting {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE session_order_codes SET accepting = $4, updated_at = now()
				WHERE tenant_id = $1::uuid AND session_id = $2::uuid AND session_product_id = $3::uuid`, tenantID, sessionID, id, w.accepting); err != nil {
				return domain.OrderSettingsView{}, fmt.Errorf("order settings accepting: %w", err)
			}
		}
	}

	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings secret: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE session_order_settings SET enabled = $3::boolean,
			secret = CASE WHEN $3::boolean THEN COALESCE(secret, $4) ELSE secret END,
			tracking_started_at = CASE WHEN $3::boolean THEN COALESCE(tracking_started_at, $5::timestamptz) ELSE tracking_started_at END,
			expires_at = CASE WHEN $3::boolean THEN COALESCE(expires_at, $6::timestamptz) ELSE expires_at END,
			updated_at = now()
		WHERE tenant_id = $1::uuid AND session_id = $2::uuid`,
		tenantID, sessionID, input.Enabled, secret, now.UTC(), now.UTC().Add(orderRetention)); err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings update: %w", err)
	}
	view, err := readOrderSettings(ctx, tx, tenantID, sessionID)
	if err != nil {
		return view, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.OrderSettingsView{}, fmt.Errorf("order settings commit: %w", err)
	}
	return view, nil
}

func (r *postgresOrderTrackingRepo) ReadOrderTracking(ctx context.Context, tenantID, sessionID string, now time.Time) (domain.OrderTrackingSnapshot, error) {
	snap := domain.OrderTrackingSnapshot{ReadAt: now.UTC(), PerCode: []domain.OrderStatsRow{}}
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return snap, fmt.Errorf("order tracking read: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only
	err = tx.QueryRow(ctx, `
		SELECT `+orderSessionEndedAtSQL+`, st.session_id IS NOT NULL, COALESCE(st.enabled, false),
			st.tracking_started_at, st.expires_at, st.last_recorded_at, COALESCE(st.watermark, 0)
		FROM stream_sessions ss
		LEFT JOIN session_order_settings st ON st.tenant_id = ss.tenant_id AND st.session_id = ss.id
		WHERE ss.tenant_id = $1::uuid AND ss.id = $2::uuid`, tenantID, sessionID).
		Scan(&snap.SessionEndedAt, &snap.Configured, &snap.Enabled, &snap.TrackingStartedAt, &snap.ExpiresAt, &snap.LastRecordedAt, &snap.Watermark)
	if errors.Is(err, pgx.ErrNoRows) {
		return snap, domain.ErrOrderTrackingSessionNotFound
	}
	if err != nil {
		return snap, fmt.Errorf("order tracking read: %w", err)
	}
	if snap.ExpiresAt != nil && !now.Before(*snap.ExpiresAt) {
		return snap, domain.ErrOrderTrackingExpired
	}
	err = tx.QueryRow(ctx, `
		SELECT recorded_comments, recorded_quantity, known_people, hidden_comments, needs_info, needs_review
		FROM order_intent_stats WHERE tenant_id = $1::uuid AND session_id = $2::uuid AND code_id IS NULL`, tenantID, sessionID).
		Scan(&snap.Session.RecordedComments, &snap.Session.RecordedQuantity, &snap.Session.KnownPeople,
			&snap.Session.HiddenComments, &snap.Session.NeedsInfo, &snap.Session.NeedsReview)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return snap, fmt.Errorf("order tracking session stats: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT c.code, p.name, c.accepting,
			COALESCE(s.recorded_comments, 0), COALESCE(s.recorded_quantity, 0), COALESCE(s.known_people, 0),
			COALESCE(s.hidden_comments, 0), COALESCE(s.needs_info, 0), COALESCE(s.needs_review, 0)
		FROM session_order_codes c
		JOIN stream_session_products sp ON sp.tenant_id = c.tenant_id AND sp.id = c.session_product_id
		JOIN product_catalog_items p ON p.tenant_id = c.tenant_id AND p.id = c.product_id
		LEFT JOIN order_intent_stats s ON s.tenant_id = c.tenant_id AND s.session_id = c.session_id AND s.code_id = c.id
		WHERE c.tenant_id = $1::uuid AND c.session_id = $2::uuid
		ORDER BY sp.display_order, sp.created_at, sp.id`, tenantID, sessionID)
	if err != nil {
		return snap, fmt.Errorf("order tracking code stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row domain.OrderStatsRow
		if err := rows.Scan(&row.Code, &row.ProductName, &row.Accepting, &row.RecordedComments, &row.RecordedQuantity,
			&row.KnownPeople, &row.HiddenComments, &row.NeedsInfo, &row.NeedsReview); err != nil {
			return snap, fmt.Errorf("order tracking code stats: %w", err)
		}
		snap.PerCode = append(snap.PerCode, row)
	}
	if err := rows.Err(); err != nil {
		return snap, fmt.Errorf("order tracking code stats: %w", err)
	}
	return snap, nil
}

// SweepOrderTracking runs the cross-tenant retention purge through the SECURITY DEFINER function of 000097, so it
// works for the owning role and for a non-owner role granted EXECUTE alike (a plain DELETE without a tenant
// context would silently see nothing under RLS).
func (r *postgresOrderTrackingRepo) SweepOrderTracking(ctx context.Context, now time.Time) (domain.OrderSweepCounts, error) {
	var out domain.OrderSweepCounts
	if err := r.db.QueryRow(ctx, `SELECT claims_deleted, secrets_cleared, results_deleted FROM order_tracking_sweep_v1($1)`, now.UTC()).
		Scan(&out.ClaimsDeleted, &out.SecretsCleared, &out.ResultsDeleted); err != nil {
		return out, fmt.Errorf("order tracking sweep: %w", err)
	}
	return out, nil
}

func (r *postgresOrderTrackingRepo) CanSweepOrderTracking(ctx context.Context) (bool, error) {
	var ok bool
	err := r.db.QueryRow(ctx, `SELECT has_function_privilege(current_user, 'public.order_tracking_sweep_v1(timestamptz)', 'EXECUTE')`).Scan(&ok)
	return ok, err
}

// ListOrderClosers returns the newest unexpired closers of a session plus summary counts over all of them. The
// explicit expires_at and tenant_id filters matter: the expired-rows policy of 000118 would otherwise let expired
// rows of any tenant through.
func (r *postgresOrderTrackingRepo) ListOrderClosers(ctx context.Context, tenantID, sessionID string, limit int, now time.Time) (domain.OrderClosersSnapshot, error) {
	snap := domain.OrderClosersSnapshot{Closers: []domain.OrderCloser{}}
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return snap, fmt.Errorf("order closers: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // read-only
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM stream_sessions WHERE tenant_id = $1::uuid AND id = $2::uuid)`,
		tenantID, sessionID).Scan(&exists); err != nil {
		return snap, fmt.Errorf("order closers session: %w", err)
	}
	if !exists {
		return snap, domain.ErrOrderTrackingSessionNotFound
	}
	s := &snap.Summary
	if err := tx.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE author_hidden), count(DISTINCT author_id), COALESCE(sum(quantity), 0)
		FROM order_intent_closers
		WHERE tenant_id = $1::uuid AND session_id = $2::uuid AND expires_at > $3`, tenantID, sessionID, now.UTC()).
		Scan(&s.Closings, &s.Hidden, &s.DistinctPeople, &s.QuantityTotal); err != nil {
		return snap, fmt.Errorf("order closers summary: %w", err)
	}
	if s.Closings > 0 {
		s.HiddenRate = float64(s.Hidden) / float64(s.Closings)
	}
	rows, err := tx.Query(ctx, `
		SELECT cl.id::text, cl.platform, cl.author_id, cl.author_name, cl.author_hidden, c.code, p.name, cl.quantity,
			cl.closed_at, cl.comment_url, cl.comment_text, cl.video_offset_seconds
		FROM order_intent_closers cl
		JOIN session_order_codes c ON c.tenant_id = cl.tenant_id AND c.id = cl.code_id
		JOIN product_catalog_items p ON p.tenant_id = c.tenant_id AND p.id = c.product_id
		WHERE cl.tenant_id = $1::uuid AND cl.session_id = $2::uuid AND cl.expires_at > $3
		ORDER BY cl.closed_at DESC, cl.id
		LIMIT $4`, tenantID, sessionID, now.UTC(), limit)
	if err != nil {
		return snap, fmt.Errorf("order closers list: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c domain.OrderCloser
		if err := rows.Scan(&c.ID, &c.Platform, &c.AuthorID, &c.AuthorName, &c.AuthorHidden, &c.Code, &c.ProductName,
			&c.Quantity, &c.ClosedAt, &c.CommentURL, &c.CommentText, &c.VideoOffsetSeconds); err != nil {
			return snap, fmt.Errorf("order closers list: %w", err)
		}
		snap.Closers = append(snap.Closers, c)
	}
	if err := rows.Err(); err != nil {
		return snap, fmt.Errorf("order closers list: %w", err)
	}
	return snap, nil
}

func (r *postgresOrderTrackingRepo) DeleteOrderClosers(ctx context.Context, tenantID, sessionID, authorID string) (int64, error) {
	tx, err := r.beginTenant(ctx, tenantID)
	if err != nil {
		return 0, fmt.Errorf("order closers delete: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	tag, err := tx.Exec(ctx, `
		DELETE FROM order_intent_closers
		WHERE tenant_id = $1::uuid AND session_id = $2::uuid AND ($3 = '' OR author_id = $3)`, tenantID, sessionID, authorID)
	if err != nil {
		return 0, fmt.Errorf("order closers delete: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("order closers delete: %w", err)
	}
	return tag.RowsAffected(), nil
}

// SweepOrderClosers is the 90-day retention purge: a plain bounded delete that works for any role because 000118
// lets every role see and delete rows past expires_at (and nothing else without a tenant context).
func (r *postgresOrderTrackingRepo) SweepOrderClosers(ctx context.Context, now time.Time, batch int) (int64, error) {
	tag, err := r.db.Exec(ctx, `
		DELETE FROM order_intent_closers WHERE id IN (
			SELECT id FROM order_intent_closers WHERE expires_at < LEAST($1::timestamptz, now()) ORDER BY expires_at LIMIT $2)`, now.UTC(), batch)
	if err != nil {
		return 0, fmt.Errorf("order closers sweep: %w", err)
	}
	return tag.RowsAffected(), nil
}
