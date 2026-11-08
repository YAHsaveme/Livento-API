package main

// Group 3A: manual wallet operations of a platform administrator, as the same durable commands as the minute grants
// (credit_commands.go). One command = one operation on ONE wallet: minutes (grant, deduct, trial) or one kind of unit, photo or
// video (grant, deduct, refund). The usage-service is reached over the internal secret exactly like the minute grant; the payload
// (including wallet, action, amounts, consume key, reference and the duplicate-trial confirmation) is immutable.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	tenantWalletsRoute   = "tenant-wallets"
	defaultMaxGrantUnits = 5000
	defaultTrialMinutes  = 10
	defaultTrialDays     = 7
	walletMinutes        = "minutes"
	walletPhoto          = "photo"
	walletVideo          = "video"
	actionGrant          = "grant"
	actionDeduct         = "deduct"
	actionRefund         = "refund"
	openCommandIndex     = "uq_platform_admin_credit_commands_open"
)

// trialDuplicateError carries the earlier trial commands for the 409 warning.
type trialDuplicateError struct{ prior []creditCommand }

func (*trialDuplicateError) Error() string { return "tenant already has a trial" }

var (
	errIdempotencyReused = errors.New("idempotency key already used with another payload")
	// every live state counts, drafts included: a draft dispatches later without taking the tenant lock again
	trialStatuses = "'draft','granted','replayed','dispatching','pending_reconciliation'"
)

func (c adminConfig) trialMinutes() int64 {
	if c.TrialMinutes > 0 {
		return int64(c.TrialMinutes)
	}
	return defaultTrialMinutes
}

func (c adminConfig) trialValidity() time.Duration {
	if c.TrialValidityDays > 0 {
		return time.Duration(c.TrialValidityDays) * 24 * time.Hour
	}
	return defaultTrialDays * 24 * time.Hour
}

func (c adminConfig) maxGrantUnits() int64 {
	if c.MaxGrantUnits > 0 {
		return int64(c.MaxGrantUnits)
	}
	return defaultMaxGrantUnits
}

// isUnitWallet: the photo and the video balance are the unit wallets; minutes are the live-minute wallet.
func isUnitWallet(wallet string) bool { return wallet == walletPhoto || wallet == walletVideo }

func (c adminConfig) maxGrantMinutes() int64 {
	if c.MaxGrantMinutes > 0 {
		return int64(c.MaxGrantMinutes)
	}
	return defaultMaxGrantMin
}

// walletKind normalizes rows written before the wallet columns existed (plain minute grants).
func (c creditCommand) walletKind() (wallet, action string) {
	wallet, action = c.Wallet, c.Action
	if wallet == "" {
		wallet = walletMinutes
	}
	if action == "" {
		action = actionGrant
	}
	return
}

type createCommandInput struct {
	Trial                 bool       `json:"trial"`
	ConfirmDuplicateTrial bool       `json:"confirm_duplicate_trial"`
	ExpiresAt             *time.Time `json:"expires_at"`
	TenantID              string     `json:"tenant_id"`
	Wallet                string     `json:"wallet"`
	Action                string     `json:"action"`
	Minutes               int64      `json:"minutes"`
	Units                 int64      `json:"units"`
	ConsumeKey            string     `json:"consume_key"`
	Ref                   string     `json:"ref"`
	Reason                string     `json:"reason"`
}

type walletCommandSpec struct {
	ExpiresAt       *time.Time
	ValiditySeconds *int64
	ID              string
	TenantID        string
	Wallet          string
	Action          string
	AmountMS        int64
	AmountUnits     int64
	ConsumeKey      string
	Ref             string
	Reason          string
	Operator        string
	Trial           bool
	DupConfirmed    bool
}

type walletCommandRepository interface {
	// CreateWalletCommand returns a *trialDuplicateError (nothing created) when spec.Trial, no confirmation was given and the tenant
	// already has a trial that granted or may have granted minutes; that check and the insert are serialized per tenant.
	CreateWalletCommand(ctx context.Context, spec walletCommandSpec) (cmd creditCommand, created bool, err error)
}

// buildCommandSpec validates the request. ok=false means 400 CREDIT_COMMAND_INVALID.
func (h *handler) buildCommandSpec(in createCommandInput, subject, idemKey string) (walletCommandSpec, bool) {
	var sp walletCommandSpec
	sp.Wallet, sp.Action = strings.ToLower(strings.TrimSpace(in.Wallet)), strings.ToLower(strings.TrimSpace(in.Action))
	if sp.Wallet == "" {
		sp.Wallet = walletMinutes
	}
	if sp.Action == "" {
		sp.Action = actionGrant
	}
	tenantID, tenantOK := canonicalUUID(in.TenantID)
	sp.TenantID = strings.ToLower(tenantID)
	sp.Reason = strings.TrimSpace(in.Reason)
	sp.Ref = strings.TrimSpace(in.Ref)
	sp.ConsumeKey = strings.TrimSpace(in.ConsumeKey)
	sp.Operator, sp.Trial, sp.DupConfirmed, sp.ExpiresAt = subject, in.Trial, in.ConfirmDuplicateTrial, in.ExpiresAt
	if idemKey != "" {
		id, ok := canonicalUUID(idemKey)
		if !ok {
			return sp, false
		}
		sp.ID = strings.ToLower(id)
	}
	if !tenantOK || !validReason(sp.Reason) || (sp.Ref != "" && !validReason(sp.Ref)) || len(sp.ConsumeKey) > 200 {
		return sp, false
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(h.now()) {
		return sp, false
	}
	if in.Trial && in.ExpiresAt != nil {
		return sp, false // handled as 422 TRIAL_EXPIRY_NOT_ALLOWED by the caller before this point
	}
	if in.ConfirmDuplicateTrial && !in.Trial {
		return sp, false
	}
	switch sp.Wallet {
	case walletMinutes:
		if in.Units != 0 || sp.ConsumeKey != "" || (sp.Action != actionGrant && sp.Action != actionDeduct) {
			return sp, false
		}
		minutes := in.Minutes
		if in.Trial {
			// A trial is exactly the configured minutes with the configured validity (unless the operator names an expiry).
			if sp.Action != actionGrant {
				return sp, false
			}
			// Always dispatch time + the configured validity: an operator cannot pick another expiry for a trial.
			minutes = h.cfg.trialMinutes()
			seconds := int64(h.cfg.trialValidity() / time.Second)
			sp.ValiditySeconds = &seconds
		}
		if minutes < 1 || minutes > h.cfg.maxGrantMinutes() || (sp.Action == actionDeduct && in.ExpiresAt != nil) {
			return sp, false
		}
		sp.AmountMS = minutes * 60_000
	case walletPhoto, walletVideo:
		if in.Trial || in.Minutes != 0 || in.Units < 1 || in.Units > h.cfg.maxGrantUnits() {
			return sp, false
		}
		switch sp.Action {
		case actionGrant, actionDeduct:
			if sp.ConsumeKey != "" {
				return sp, false
			}
		case actionRefund:
			// Refunding a consumption returns units to its original lots (and expiry): no expiry of its own.
			if sp.ConsumeKey != "" && in.ExpiresAt != nil {
				return sp, false
			}
		default:
			return sp, false
		}
		if sp.Action == actionDeduct && in.ExpiresAt != nil {
			return sp, false
		}
		sp.AmountUnits = in.Units
	default:
		return sp, false
	}
	return sp, true
}

func (h *handler) createCommand(w http.ResponseWriter, r *http.Request, repo creditRepository, subject string) {
	var in createCommandInput
	if !decodeStrict(w, r, &in) {
		writeError(w, 400, "CREDIT_COMMAND_INVALID")
		return
	}
	if in.Trial && in.ExpiresAt != nil {
		writeJSON(w, 422, map[string]any{"error": map[string]string{"code": "TRIAL_EXPIRY_NOT_ALLOWED", "message": "Dùng thử luôn hết hạn sau số ngày cấu hình, không chọn ngày hết hạn."}})
		return
	}
	sp, ok := h.buildCommandSpec(in, subject, r.Header.Get("Idempotency-Key"))
	if !ok {
		writeError(w, 400, "CREDIT_COMMAND_INVALID")
		return
	}
	if !h.allowedCreditWrite(subject, h.now().UTC()) {
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var cmd creditCommand
	var created bool
	var err error
	if wr, ok := repo.(walletCommandRepository); ok {
		cmd, created, err = wr.CreateWalletCommand(ctx, sp)
		var dup *trialDuplicateError
		if errors.As(err, &dup) {
			writeTrialWarning(w, dup.prior)
			return
		}
	} else {
		cmd, created, err = h.createLegacyCommand(ctx, repo, sp)
	}
	switch {
	case errors.Is(err, errTenantNotFound):
		writeError(w, 404, "CREDIT_TENANT_NOT_FOUND")
		return
	case errors.Is(err, errIdempotencyReused):
		writeError(w, 409, "IDEMPOTENCY_KEY_REUSED")
		return
	case err != nil:
		writeError(w, 503, "CREDIT_COMMANDS_UNAVAILABLE")
		return
	}
	status := 200
	if created {
		status = 201
	}
	writeJSON(w, status, map[string]any{"command": cmd, "created": created})
}

// createLegacyCommand serves a store that only knows plain minute grants (kept for stores without the wallet columns).
func (h *handler) createLegacyCommand(ctx context.Context, repo creditRepository, sp walletCommandSpec) (creditCommand, bool, error) {
	if sp.Wallet != walletMinutes || sp.Action != actionGrant || sp.ID != "" || sp.Ref != "" {
		return creditCommand{}, false, errors.New("wallet commands unavailable")
	}
	switch {
	case sp.Trial && sp.ExpiresAt == nil:
		extended, ok := repo.(interface {
			CreateTrialCreditCommand(context.Context, string, string, string) (creditCommand, bool, error)
		})
		if !ok {
			return creditCommand{}, false, errors.New("trial commands unavailable")
		}
		return extended.CreateTrialCreditCommand(ctx, sp.TenantID, sp.Reason, sp.Operator)
	case sp.ExpiresAt != nil:
		extended, ok := repo.(interface {
			CreateCreditCommandWithExpiry(context.Context, string, int64, string, string, *time.Time) (creditCommand, bool, error)
		})
		if !ok {
			return creditCommand{}, false, errors.New("expiry commands unavailable")
		}
		return extended.CreateCreditCommandWithExpiry(ctx, sp.TenantID, sp.AmountMS, sp.Reason, sp.Operator, sp.ExpiresAt)
	}
	return repo.CreateCreditCommand(ctx, sp.TenantID, sp.AmountMS, sp.Reason, sp.Operator)
}

func writeTrialWarning(w http.ResponseWriter, prior []creditCommand) {
	previous := make([]map[string]any, 0, len(prior))
	for _, c := range prior {
		previous = append(previous, map[string]any{"command_id": c.ID, "status": c.Status, "minutes": c.Minutes,
			"created_by": c.CreatedBy, "created_at": c.CreatedAt, "expires_at": c.ExpiresAt})
	}
	writeJSON(w, 409, map[string]any{
		"error":   map[string]string{"code": "TRIAL_ALREADY_GRANTED", "message": "Workspace này đã được cấp dùng thử trước đó."},
		"details": map[string]any{"previous": previous, "confirm_with": "confirm_duplicate_trial"},
	})
}

// ---- dispatch to usage-service ---------------------------------------------------------------

// walletApplier is implemented by the usage-service client: it sends the immutable payload of a non-minute-grant command.
type walletApplier interface {
	Apply(ctx context.Context, cmd creditCommand) (status int, replayed bool, code string, err error)
}

func dispatchCommand(ctx context.Context, granter creditGranter, cmd creditCommand) (int, bool, string, error) {
	if wallet, action := cmd.walletKind(); wallet == walletMinutes && action == actionGrant {
		status, replayed, err := granter.Grant(ctx, grantRequest{TenantID: cmd.TenantID, AmountMS: cmd.AmountMS,
			Actor: cmd.CreatedBy, Reason: cmd.Reason, Key: cmd.GrantKey, Ref: cmd.ID, ExpiresAt: cmd.ExpiresAt, AvailableAt: commandAvailableAt(cmd)})
		return status, replayed, "", err
	}
	applier, ok := granter.(walletApplier)
	if !ok {
		return 0, false, "", errors.New("wallet operations unavailable")
	}
	return applier.Apply(ctx, cmd)
}

// definiteRefusals are usage-service 409 answers that are given BEFORE anything is written (unlike a key conflict, which
// proves an entry exists): the operation certainly did not happen.
var definiteRefusals = map[string]bool{"UNIT_CONSUMPTION_FENCED": true, "UNIT_WALLET_INSUFFICIENT": true, "UNIT_WALLET_NOT_REFUNDABLE": true, "LIVE_CREDIT_INSUFFICIENT": true}

func classifyOutcome(httpStatus int, code string, replayed bool, err error, reconcile bool) (status, event string) {
	if err == nil && httpStatus == http.StatusConflict && definiteRefusals[code] {
		if reconcile {
			return cmdPendingReconc, "failed"
		}
		return cmdRejected, "rejected"
	}
	return classifyGrant(httpStatus, replayed, err, reconcile)
}

func (c *usageClient) Apply(ctx context.Context, cmd creditCommand) (int, bool, string, error) {
	wallet, action := cmd.walletKind()
	amount := int64(0)
	if cmd.AmountUnits != nil {
		amount = *cmd.AmountUnits
	}
	base := map[string]any{"tenant_id": cmd.TenantID, "actor_id": cmd.CreatedBy, "reason": cmd.Reason}
	var path string
	switch {
	case wallet == walletMinutes && action == actionDeduct:
		path = "/internal/v1/live-credits/deductions"
		base["amount_ms"], base["deduct_key"] = cmd.AmountMS, cmd.GrantKey
	case isUnitWallet(wallet) && action == actionDeduct:
		path = "/internal/v1/unit-wallet/consumptions"
		base["unit_kind"], base["amount"], base["request_key"] = wallet, amount, cmd.GrantKey
	case isUnitWallet(wallet) && action == actionRefund && cmd.ConsumeKey != nil:
		path = "/internal/v1/unit-wallet/refunds"
		base["unit_kind"], base["amount"], base["consume_key"], base["refund_key"] = wallet, amount, *cmd.ConsumeKey, cmd.GrantKey
	case isUnitWallet(wallet) && (action == actionGrant || action == actionRefund):
		path = "/internal/v1/unit-wallet/grants"
		base["unit_kind"], base["amount"], base["grant_key"] = wallet, amount, cmd.GrantKey
		base["expires_at"], base["available_at"] = cmd.ExpiresAt, commandAvailableAt(cmd)
	default:
		return 0, false, "", errors.New("unsupported wallet operation")
	}
	body, err := json.Marshal(base)
	if err != nil {
		return 0, false, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, false, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, false, "", fmt.Errorf("wallet request: %w", err)
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode != http.StatusOK {
		var env struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &env)
		return resp.StatusCode, false, env.Error.Code, nil
	}
	if readErr != nil {
		return resp.StatusCode, false, "", readErr
	}
	type answer struct {
		Replayed  *bool  `json:"replayed"`
		Balance   *int64 `json:"balance"`
		BalanceMS *int64 `json:"balance_ms"`
	}
	var reply struct {
		answer
		Data answer `json:"data"`
	}
	if json.Unmarshal(data, &reply) != nil {
		return resp.StatusCode, false, "", errors.New("wallet reply is not an answer")
	}
	got := reply.answer
	if got.Replayed == nil {
		got = reply.Data
	}
	if got.Replayed == nil || (got.Balance == nil && got.BalanceMS == nil) {
		return resp.StatusCode, false, "", errors.New("wallet reply is not an answer")
	}
	return resp.StatusCode, *got.Replayed, "", nil
}

// ---- Postgres --------------------------------------------------------------------------------

func sameWalletPayload(c creditCommand, sp walletCommandSpec) bool {
	wallet, action := c.walletKind()
	var units int64
	if c.AmountUnits != nil {
		units = *c.AmountUnits
	}
	consume := ""
	if c.ConsumeKey != nil {
		consume = *c.ConsumeKey
	}
	ref := ""
	if c.Ref != nil {
		ref = *c.Ref
	}
	same := strings.EqualFold(c.TenantID, sp.TenantID) && wallet == sp.Wallet && action == sp.Action && c.AmountMS == sp.AmountMS &&
		units == sp.AmountUnits && c.Trial == sp.Trial && c.DuplicateTrialConfirmed == sp.DupConfirmed && consume == sp.ConsumeKey &&
		ref == sp.Ref && c.Reason == sp.Reason
	if !same || c.Trial {
		return same // a trial's expiry is derived at dispatch, so it is not part of the comparison
	}
	// an explicit expiry is part of the request (microsecond precision, as stored)
	if (c.ExpiresAt == nil) != (sp.ExpiresAt == nil) {
		return false
	}
	return c.ExpiresAt == nil || c.ExpiresAt.UTC().Truncate(time.Microsecond).Equal(sp.ExpiresAt.UTC().Truncate(time.Microsecond))
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (p *pgRepository) CreateWalletCommand(ctx context.Context, sp walletCommandSpec) (creditCommand, bool, error) {
	cmd, created, err := p.createWalletOnce(ctx, sp)
	if errors.Is(err, errCommandNotFound) { // the open command (or the keyed one) was resolved/created in between: once more
		return p.createWalletOnce(ctx, sp)
	}
	return cmd, created, err
}

func (p *pgRepository) createWalletOnce(ctx context.Context, sp walletCommandSpec) (creditCommand, bool, error) {
	pool, err := p.commandsPool()
	if err != nil {
		return creditCommand{}, false, err
	}
	id := sp.ID
	if id == "" {
		id = uuid.NewString()
	} else {
		existing, getErr := scanCommand(pool.QueryRow(ctx, `SELECT `+commandColumns+` FROM platform_admin_credit_commands WHERE id = $1::uuid`, id))
		switch {
		case getErr == nil:
			if !sameWalletPayload(existing, sp) {
				return creditCommand{}, false, errIdempotencyReused
			}
			return existing, false, nil
		case !errors.Is(getErr, errCommandNotFound):
			return creditCommand{}, false, getErr
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return creditCommand{}, false, err
	}
	defer tx.Rollback(ctx)
	if sp.Trial && !sp.DupConfirmed {
		// Two concurrent trial requests of one tenant take turns here: the second sees what the first committed.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('wallet_trial:' || $1::text, 0))`, sp.TenantID); err != nil {
			return creditCommand{}, false, err
		}
		prior, err := priorTrials(ctx, tx, sp.TenantID, id)
		if err != nil {
			return creditCommand{}, false, err
		}
		if len(prior) > 0 {
			return creditCommand{}, false, &trialDuplicateError{prior}
		}
	}
	var units any
	if isUnitWallet(sp.Wallet) {
		units = sp.AmountUnits
	}
	cmd, err := scanCommand(tx.QueryRow(ctx, `
		INSERT INTO platform_admin_credit_commands (id, tenant_id, amount_ms, reason, grant_key, created_by, expires_at, validity_seconds,
			wallet, action, trial, duplicate_trial_confirmed, amount_units, consume_key, ref)
		VALUES ($1::uuid, $2::uuid, $3, $4, 'admin:' || $1::text, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		RETURNING `+commandColumns, id, sp.TenantID, sp.AmountMS, sp.Reason, sp.Operator, sp.ExpiresAt, sp.ValiditySeconds,
		sp.Wallet, sp.Action, sp.Trial, sp.DupConfirmed, units, nilIfEmpty(sp.ConsumeKey), nilIfEmpty(sp.Ref)))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch {
			case pgErr.Code == "23503": // the tenant does not exist
				return creditCommand{}, false, errTenantNotFound
			case pgErr.Code == "23505" && pgErr.ConstraintName == openCommandIndex: // one unresolved command per tenant: return it
				_ = tx.Rollback(ctx)
				existing, getErr := scanCommand(pool.QueryRow(ctx, `
					SELECT `+commandColumns+` FROM platform_admin_credit_commands
					WHERE tenant_id = $1::uuid AND status IN ('draft','dispatching','pending_reconciliation')`, sp.TenantID))
				return existing, false, getErr
			case pgErr.Code == "23505": // the keyed command appeared concurrently
				return creditCommand{}, false, errCommandNotFound
			}
		}
		return creditCommand{}, false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_admin_credit_command_events (command_id, operator, event) VALUES ($1::uuid, $2, 'created')`, id, sp.Operator); err != nil {
		return creditCommand{}, false, err
	}
	return cmd, true, tx.Commit(ctx)
}

type commandQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// PriorTrialGrants lists trial commands of the tenant that granted, or may have granted, minutes (excluding excludeID).
func (p *pgRepository) PriorTrialGrants(ctx context.Context, tenantID, excludeID string) ([]creditCommand, error) {
	pool, err := p.commandsPool()
	if err != nil {
		return nil, err
	}
	return priorTrials(ctx, pool, tenantID, excludeID)
}

func priorTrials(ctx context.Context, q commandQuerier, tenantID, excludeID string) ([]creditCommand, error) {
	rows, err := q.Query(ctx, `SELECT `+commandColumns+` FROM platform_admin_credit_commands
		WHERE tenant_id = $1::uuid AND trial AND status IN (`+trialStatuses+`) AND ($2 = '' OR id <> $2::uuid)
		ORDER BY created_at DESC LIMIT 5`, tenantID, excludeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]creditCommand, 0)
	for rows.Next() {
		c, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- wallet view -----------------------------------------------------------------------------

type walletSource struct {
	Type string `json:"type"` // admin (a wallet command), order, legacy, other
	Ref  string `json:"ref"`  // the command id, the order id, or the raw key
}

type walletLotView struct {
	ID          string       `json:"id"`
	Source      walletSource `json:"source"`
	Granted     int64        `json:"granted"`
	Remaining   int64        `json:"remaining"`
	AvailableAt time.Time    `json:"available_at"`
	ExpiresAt   *time.Time   `json:"expires_at"`
	Status      string       `json:"status"` // active, scheduled, expired, exhausted
}

type walletEntryView struct {
	Kind      string    `json:"kind"`
	Direction string    `json:"direction"` // "in" adds to the wallet, "out" takes from it
	Amount    int64     `json:"amount"`
	Reason    string    `json:"reason"`
	ActorID   string    `json:"actor_id"`
	Key       string    `json:"key"`
	CreatedAt time.Time `json:"created_at"`
}

type walletSide struct {
	Unit             string            `json:"unit"` // ms for minutes, units for photo/video
	Balance          int64             `json:"balance"`
	NearestExpiresAt *time.Time        `json:"nearest_expires_at"`
	LotsTruncated    bool              `json:"lots_truncated"`
	Lots             []walletLotView   `json:"lots"`
	Ledger           []walletEntryView `json:"ledger"`
}

type tenantWalletsView struct {
	TenantID   string     `json:"tenant_id"`
	ObservedAt time.Time  `json:"observed_at"`
	Minutes    walletSide `json:"minutes"`
	Photo      walletSide `json:"photo_units"`
	Video      walletSide `json:"video_units"`
}

// walletViewer is implemented by the usage-service client.
type walletViewer interface {
	AdminWalletView(ctx context.Context, wallet, tenantID string, limit int, now time.Time) (walletSide, error)
}

func sourceOfKey(key string) walletSource {
	key = strings.TrimPrefix(key, "grant:")
	switch {
	case key == "legacy":
		return walletSource{"legacy", ""}
	case strings.HasPrefix(key, "admin:"):
		return walletSource{"admin", strings.TrimPrefix(key, "admin:")}
	case strings.HasPrefix(key, "order:"):
		return walletSource{"order", strings.TrimPrefix(key, "order:")}
	}
	return walletSource{"other", key}
}

func lotStatus(remaining int64, available time.Time, expires *time.Time, now time.Time) string {
	switch {
	case expires != nil && !expires.After(now):
		return "expired"
	case remaining <= 0:
		return "exhausted"
	case available.After(now):
		return "scheduled"
	}
	return "active"
}

func (c *usageClient) AdminWalletView(ctx context.Context, wallet, tenantID string, limit int, now time.Time) (walletSide, error) {
	out := walletSide{Unit: "ms", Lots: []walletLotView{}, Ledger: []walletEntryView{}}
	path, query := "/internal/v1/live-credits/tenants/", "?limit="+strconv.Itoa(limit)
	if isUnitWallet(wallet) {
		out.Unit, path, query = "units", "/internal/v1/unit-wallet/tenants/", "?kind="+wallet+"&limit="+strconv.Itoa(limit)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path+url.PathEscape(tenantID)+"/admin-view"+query, nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("usage-service answered HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return out, err
	}
	type wire struct {
		Balance          *int64     `json:"balance"`
		BalanceMS        *int64     `json:"balance_ms"`
		NearestExpiresAt *time.Time `json:"nearest_expires_at"`
		Lots             []struct {
			ID          string     `json:"id"`
			SourceKey   string     `json:"source_key"`
			Granted     int64      `json:"granted"`
			GrantedMS   int64      `json:"granted_ms"`
			Remaining   int64      `json:"remaining"`
			RemainingMS int64      `json:"remaining_ms"`
			AvailableAt time.Time  `json:"available_at"`
			ExpiresAt   *time.Time `json:"expires_at"`
		} `json:"lots"`
		Ledger []struct {
			Kind       string    `json:"kind"`
			Direction  string    `json:"direction"`
			Amount     int64     `json:"amount"`
			AmountMS   int64     `json:"amount_ms"`
			Reason     string    `json:"reason"`
			ReasonCode string    `json:"reason_code"`
			ActorID    string    `json:"actor_id"`
			Key        string    `json:"key"`
			CreatedAt  time.Time `json:"created_at"`
		} `json:"ledger"`
	}
	var env struct {
		wire
		Data *wire `json:"data"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return out, err
	}
	w := env.wire
	if env.Data != nil {
		w = *env.Data
	}
	for _, l := range w.Lots {
		granted, remaining := l.Granted+l.GrantedMS, l.Remaining+l.RemainingMS
		status := lotStatus(remaining, l.AvailableAt, l.ExpiresAt, now)
		if status == "active" {
			out.Balance += remaining
			if l.ExpiresAt != nil && (out.NearestExpiresAt == nil || l.ExpiresAt.Before(*out.NearestExpiresAt)) {
				out.NearestExpiresAt = l.ExpiresAt
			}
		}
		out.Lots = append(out.Lots, walletLotView{ID: l.ID, Source: sourceOfKey(l.SourceKey), Granted: granted, Remaining: remaining,
			AvailableAt: l.AvailableAt, ExpiresAt: l.ExpiresAt, Status: status})
	}
	out.LotsTruncated = len(w.Lots) >= 100
	// the totals cover every lot (the list is only the newest 100) and count overdrawn minute lots
	if w.Balance != nil {
		out.Balance, out.NearestExpiresAt = *w.Balance, w.NearestExpiresAt
	} else if w.BalanceMS != nil {
		out.Balance, out.NearestExpiresAt = *w.BalanceMS, w.NearestExpiresAt
	}
	for _, e := range w.Ledger {
		dir := e.Direction
		if dir == "" { // the unit ledger has kinds only
			dir = "in"
			if e.Kind == "consume" {
				dir = "out"
			}
		} else if dir == "credit" { // the live-minute ledger keeps its internal words; the admin view speaks in/out
			dir = "in"
		} else if dir == "debit" {
			dir = "out"
		}
		out.Ledger = append(out.Ledger, walletEntryView{Kind: e.Kind, Direction: dir, Amount: e.Amount + e.AmountMS,
			Reason: e.Reason + e.ReasonCode, ActorID: e.ActorID, Key: e.Key, CreatedAt: e.CreatedAt})
	}
	return out, nil
}

func (h *handler) tenantWallets(w http.ResponseWriter, r *http.Request, granter creditGranter) {
	viewer, ok := granter.(walletViewer)
	values, err := url.ParseQuery(r.URL.RawQuery)
	limit := 20
	for k, v := range values {
		if k != "limit" || len(v) != 1 {
			err = errors.New("unsupported query")
		}
	}
	if n := values.Get("limit"); n != "" && err == nil {
		if limit, err = strconv.Atoi(n); err == nil && (limit < 1 || limit > 100) {
			err = errors.New("limit out of range")
		}
	}
	tenant, tenantOK := canonicalUUID(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, adminPrefix+"tenants/"), "/wallets"))
	if r.Method != http.MethodGet || err != nil || !tenantOK {
		if r.Method != http.MethodGet {
			writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
			return
		}
		writeError(w, 400, "CREDIT_TENANT_INVALID")
		return
	}
	if !ok {
		writeError(w, 503, "WALLETS_UNAVAILABLE")
		return
	}
	tenant = strings.ToLower(tenant)
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	now := h.now().UTC()
	minutes, merr := viewer.AdminWalletView(ctx, walletMinutes, tenant, limit, now)
	photo, perr := viewer.AdminWalletView(ctx, walletPhoto, tenant, limit, now)
	video, verr := viewer.AdminWalletView(ctx, walletVideo, tenant, limit, now)
	if merr != nil || perr != nil || verr != nil {
		writeError(w, 503, "WALLETS_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, tenantWalletsView{TenantID: tenant, ObservedAt: now, Minutes: minutes, Photo: photo, Video: video})
}
