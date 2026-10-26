package main

// M4: manual Live Credit grants by a platform administrator, as DURABLE COMMANDS.
//
// A command is created first (it only records intent), then dispatched. Its payload (tenant, amount,
// reason, grant key `admin:<id>`, the CREATING admin as the grant actor) is immutable, so any retry,
// from any admin, sends the identical grant and the ledger answers "replayed". Every step is appended
// to an append-only event log that records which admin did it. "Fail closed" applies BEFORE dispatch
// (no durable `dispatch_requested` event, no call); it cannot undo a grant usage-service already
// committed, so an ambiguous outcome is `pending_reconciliation`, resolved by `reconcile`.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	creditPrefix         = adminPrefix + "credit-commands"
	creditSummaryRoute   = "credit-summary"
	creditCommandsRoute  = "credit-commands"
	creditWritePerMinute = 10
	defaultMaxGrantMin   = 600
	defaultTrialValidity = 14 * 24 * time.Hour
	// usage-service stores the reason in live_credit_ledger_entries.reason_code VARCHAR(64): a longer
	// reason would be accepted here and then fail forever at the ledger (a stranded command).
	maxReasonRunes = 64
	// A `dispatching` command is reconcilable only after this long (the call has an 8 s timeout and the
	// outcome record 5 s): reconciling a dispatch that is still in flight would race it.
	dispatchStaleAfter = 2 * time.Minute
)

const (
	cmdDraft         = "draft"
	cmdDispatching   = "dispatching"
	cmdGranted       = "granted"
	cmdReplayed      = "replayed"
	cmdRejected      = "rejected"
	cmdFailed        = "failed"
	cmdPendingReconc = "pending_reconciliation"
)

var validCommandStatuses = map[string]bool{cmdDraft: true, cmdDispatching: true, cmdGranted: true, cmdReplayed: true,
	cmdRejected: true, cmdFailed: true, cmdPendingReconc: true}

var (
	errCommandNotFound = errors.New("credit command not found")
	errCommandState    = errors.New("credit command is not in a state that allows this action")
	errTenantNotFound  = errors.New("tenant not found")
)

type creditCommand struct {
	GrantAvailableAt *time.Time `json:"grant_available_at,omitempty"`
	ValiditySeconds  *int64     `json:"validity_seconds,omitempty"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	ID               string     `json:"id"`
	TenantID         string     `json:"tenant_id"`
	AmountMS         int64      `json:"amount_ms"`
	Minutes          int64      `json:"minutes"`
	Reason           string     `json:"reason"`
	Status           string     `json:"status"`
	CreatedBy        string     `json:"created_by"`
	LastHTTPStatus   *int       `json:"last_http_status,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	GrantKey         string     `json:"grant_key"`
}

type creditRepository interface {
	// CreateCreditCommand returns the tenant's single unresolved command if one exists (created=false).
	CreateCreditCommand(ctx context.Context, tenantID string, amountMS int64, reason, operator string) (cmd creditCommand, created bool, err error)
	GetCreditCommand(ctx context.Context, id string) (creditCommand, error)
	ListCreditCommands(ctx context.Context, tenantID, status string, limit int) ([]creditCommand, error)
	// BeginDispatch atomically moves draft -> dispatching AND records dispatch_requested.
	BeginDispatch(ctx context.Context, id, operator string) (creditCommand, error)
	// BeginReconcile records reconcile_requested for a dispatching / pending_reconciliation command.
	BeginReconcile(ctx context.Context, id, operator string) (creditCommand, error)
	FinishCreditCommand(ctx context.Context, id, operator, status, event string, httpStatus int, detail string) error
}

type grantRequest struct {
	AvailableAt *time.Time
	ExpiresAt   *time.Time
	TenantID    string
	AmountMS    int64
	Actor       string
	Reason      string
	Key         string
	Ref         string
}

type creditGranter interface {
	// Grant returns the HTTP status usage-service answered (0 when no answer was received).
	Grant(ctx context.Context, request grantRequest) (status int, replayed bool, err error)
	TenantSummary(ctx context.Context, tenantID string) (creditSummary, error)
}

type creditSummary struct {
	Lots             []creditSummaryLot `json:"lots"`
	NearestExpiresAt *time.Time         `json:"nearest_expires_at"`
	BalanceMS        int64              `json:"balance_ms"`
	GrantedMS        int64              `json:"granted_ms"`
	UsedMS           int64              `json:"used_ms"`
	OutstandingLease int64              `json:"outstanding_lease_ms"`
}

type creditSummaryLot struct {
	ID          string     `json:"id"`
	GrantedMS   int64      `json:"granted_ms"`
	RemainingMS int64      `json:"remaining_ms"`
	AvailableAt time.Time  `json:"available_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

// ---- handler ---------------------------------------------------------------------------------

// canonicalUUID accepts only the canonical lower/upper-case form (uuid.Parse also accepts urn:, braces
// and 32-hex forms, which the database would then reject as a 500).
func canonicalUUID(s string) (string, bool) {
	u, err := uuid.Parse(s)
	if err != nil || !strings.EqualFold(s, u.String()) {
		return "", false
	}
	return u.String(), true
}

func validReason(reason string) bool {
	n := 0
	for _, r := range reason {
		// Printable characters and plain spaces only: no control, zero-width, bidi-override or line/paragraph separators.
		if r != ' ' && !unicode.IsPrint(r) {
			return false
		}
		n++
	}
	return n >= 3 && n <= maxReasonRunes
}

func creditRouteOf(path string) string {
	switch {
	case path == creditPrefix || strings.HasPrefix(path, creditPrefix+"/"):
		return creditCommandsRoute
	case strings.HasPrefix(path, adminPrefix+"tenants/") && strings.HasSuffix(path, "/credit-summary"):
		return creditSummaryRoute
	}
	return ""
}

func (h *handler) allowedCreditWrite(subject string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.writeStart.IsZero() || now.Sub(h.writeStart) >= time.Minute {
		h.writeStart = now
		h.writes = map[string]int{}
	}
	h.writes[subject]++
	return h.writes[subject] <= creditWritePerMinute
}

func (h *handler) creditEnabled() (creditRepository, creditGranter, bool) {
	repo, ok := h.repo.(creditRepository)
	if !ok || !h.cfg.CreditEnabled || h.granter == nil {
		return nil, nil, false
	}
	return repo, h.granter, true
}

func (h *handler) creditAPI(w http.ResponseWriter, r *http.Request, subject, route string) {
	repo, granter, ok := h.creditEnabled()
	if !ok {
		writeError(w, 404, "CREDIT_GRANTS_UNAVAILABLE")
		return
	}
	// Fail closed before anything is read or written: the access is durable first.
	if err := h.audit(r.Context(), auditRecord{Subject: subject, Route: route, Outcome: "allowed"}); err != nil {
		writeError(w, 503, "PLATFORM_ADMIN_AUDIT_UNAVAILABLE")
		return
	}
	if route == creditSummaryRoute {
		h.creditSummaryRoute(w, r, granter)
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, creditPrefix), "/")
	switch {
	case rest == "" && r.Method == http.MethodPost:
		h.createCommand(w, r, repo, subject)
	case rest == "" && r.Method == http.MethodGet:
		h.listCommands(w, r, repo)
	case strings.HasSuffix(rest, "/dispatch") && r.Method == http.MethodPost:
		h.runCommand(w, r, repo, granter, subject, strings.TrimSuffix(rest, "/dispatch"), false)
	case strings.HasSuffix(rest, "/reconcile") && r.Method == http.MethodPost:
		h.runCommand(w, r, repo, granter, subject, strings.TrimSuffix(rest, "/reconcile"), true)
	case rest != "" && !strings.Contains(rest, "/") && r.Method == http.MethodGet:
		h.getCommand(w, r, repo, rest)
	default:
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
	}
}

func (h *handler) creditSummaryRoute(w http.ResponseWriter, r *http.Request, granter creditGranter) {
	if r.Method != http.MethodGet || r.URL.RawQuery != "" {
		writeError(w, 404, "PLATFORM_ADMIN_ROUTE_UNAVAILABLE")
		return
	}
	tenant, ok := canonicalUUID(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, adminPrefix+"tenants/"), "/credit-summary"))
	if !ok {
		writeError(w, 400, "CREDIT_TENANT_INVALID")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	summary, err := granter.TenantSummary(ctx, tenant)
	if err != nil {
		writeError(w, 503, "CREDIT_SUMMARY_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, summary)
}

type createCommandInput struct {
	Trial     bool       `json:"trial"`
	ExpiresAt *time.Time `json:"expires_at"`
	TenantID  string     `json:"tenant_id"`
	Minutes   int64      `json:"minutes"`
	Reason    string     `json:"reason"`
}

func decodeStrict(w http.ResponseWriter, r *http.Request, into any) bool {
	return decodeStrictLimit(w, r, into, 2048)
}

func decodeStrictLimit(w http.ResponseWriter, r *http.Request, into any, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return false
	}
	var extra any
	return dec.Decode(&extra) == io.EOF
}

func (h *handler) createCommand(w http.ResponseWriter, r *http.Request, repo creditRepository, subject string) {
	var in createCommandInput
	if !decodeStrict(w, r, &in) {
		writeError(w, 400, "CREDIT_COMMAND_INVALID")
		return
	}
	if in.Trial {
		in.Minutes = 10
		if in.Reason == "" {
			in.Reason = "trial"
		}

	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(h.now()) {
		writeError(w, 400, "CREDIT_COMMAND_INVALID")
		return
	}
	maxMinutes := int64(h.cfg.MaxGrantMinutes)
	if maxMinutes <= 0 {
		maxMinutes = defaultMaxGrantMin
	}
	reason := strings.TrimSpace(in.Reason)
	tenantID, tenantOK := canonicalUUID(in.TenantID)
	if !tenantOK || in.Minutes < 1 || in.Minutes > maxMinutes || !validReason(reason) {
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
	if in.Trial && in.ExpiresAt == nil {
		extended, ok := repo.(interface {
			CreateTrialCreditCommand(context.Context, string, string, string) (creditCommand, bool, error)
		})
		if !ok {
			writeError(w, 503, "CREDIT_COMMANDS_UNAVAILABLE")
			return
		}
		cmd, created, err = extended.CreateTrialCreditCommand(ctx, strings.ToLower(tenantID), reason, subject)
	} else if in.ExpiresAt != nil {
		extended, ok := repo.(interface {
			CreateCreditCommandWithExpiry(context.Context, string, int64, string, string, *time.Time) (creditCommand, bool, error)
		})
		if !ok {
			writeError(w, 503, "CREDIT_COMMANDS_UNAVAILABLE")
			return
		}
		cmd, created, err = extended.CreateCreditCommandWithExpiry(ctx, strings.ToLower(tenantID), in.Minutes*60_000, reason, subject, in.ExpiresAt)
	} else {
		cmd, created, err = repo.CreateCreditCommand(ctx, strings.ToLower(tenantID), in.Minutes*60_000, reason, subject)
	}
	if errors.Is(err, errTenantNotFound) {
		writeError(w, 404, "CREDIT_TENANT_NOT_FOUND")
		return
	}
	if err != nil {
		writeError(w, 503, "CREDIT_COMMANDS_UNAVAILABLE")
		return
	}
	status := 200
	if created {
		status = 201
	}
	writeJSON(w, status, map[string]any{"command": cmd, "created": created})
}

func (h *handler) listCommands(w http.ResponseWriter, r *http.Request, repo creditRepository) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, 400, "CREDIT_COMMAND_INVALID")
		return
	}
	tenant, status := values.Get("tenant_id"), values.Get("status")
	if tenant != "" {
		var ok bool
		if tenant, ok = canonicalUUID(tenant); !ok {
			writeError(w, 400, "CREDIT_COMMAND_INVALID")
			return
		}
	}
	if status != "" && !validCommandStatuses[status] {
		writeError(w, 400, "CREDIT_COMMAND_INVALID")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	list, err := repo.ListCreditCommands(ctx, strings.ToLower(tenant), status, 50)
	if err != nil {
		writeError(w, 503, "CREDIT_COMMANDS_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, map[string]any{"commands": list})
}

func (h *handler) getCommand(w http.ResponseWriter, r *http.Request, repo creditRepository, id string) {
	id, ok := canonicalUUID(id)
	if !ok {
		writeError(w, 400, "CREDIT_COMMAND_INVALID")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	cmd, err := repo.GetCreditCommand(ctx, strings.ToLower(id))
	if errors.Is(err, errCommandNotFound) {
		writeError(w, 404, "CREDIT_COMMAND_NOT_FOUND")
		return
	}
	if err != nil {
		writeError(w, 503, "CREDIT_COMMANDS_UNAVAILABLE")
		return
	}
	writeJSON(w, 200, map[string]any{"command": cmd})
}

// runCommand dispatches a draft command or reconciles an ambiguous one. Both send the identical,
// immutable grant (same key, same actor = the creating admin, same basis).
func (h *handler) runCommand(w http.ResponseWriter, r *http.Request, repo creditRepository, granter creditGranter, subject, id string, reconcile bool) {
	id, idOK := canonicalUUID(id)
	if !idOK {
		writeError(w, 400, "CREDIT_COMMAND_INVALID")
		return
	}
	if !h.allowedCreditWrite(subject, h.now().UTC()) {
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "PLATFORM_ADMIN_RATE_LIMITED")
		return
	}
	id = strings.ToLower(id)
	begin := repo.BeginDispatch
	if reconcile {
		begin = repo.BeginReconcile
	}
	startCtx, cancelStart := context.WithTimeout(r.Context(), 5*time.Second)
	cmd, err := begin(startCtx, id, subject)
	cancelStart()
	switch {
	case errors.Is(err, errCommandNotFound):
		writeError(w, 404, "CREDIT_COMMAND_NOT_FOUND")
		return
	case errors.Is(err, errCommandState):
		writeJSON(w, 409, map[string]any{"error": map[string]string{"code": "CREDIT_COMMAND_STATE", "message": "Lệnh không ở trạng thái cho phép thao tác này."}, "command": cmd})
		return
	case err != nil:
		// The durable pre-dispatch record could not be written: nothing was sent.
		writeError(w, 503, "CREDIT_COMMANDS_UNAVAILABLE")
		return
	}

	// The call and its outcome record are detached from the request: a closed browser tab must not
	// leave a granted-but-unrecorded command behind.
	callCtx, cancelCall := context.WithTimeout(context.WithoutCancel(r.Context()), 8*time.Second)
	httpStatus, replayed, grantErr := granter.Grant(callCtx, grantRequest{TenantID: cmd.TenantID, AmountMS: cmd.AmountMS,
		Actor: cmd.CreatedBy, Reason: cmd.Reason, Key: cmd.GrantKey, Ref: cmd.ID, ExpiresAt: cmd.ExpiresAt, AvailableAt: commandAvailableAt(cmd)})
	cancelCall()
	status, event := classifyGrant(httpStatus, replayed, grantErr, reconcile)

	finishCtx, cancelFinish := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancelFinish()
	if err := repo.FinishCreditCommand(finishCtx, cmd.ID, subject, status, event, httpStatus, grantDetail(grantErr)); errors.Is(err, errCommandState) {
		// Someone else already resolved the command (for example a reconcile that got a definite answer):
		// that state wins and is never overwritten by this late outcome.
		current, getErr := repo.GetCreditCommand(finishCtx, cmd.ID)
		if getErr != nil {
			writeError(w, 503, "CREDIT_COMMANDS_UNAVAILABLE")
			return
		}
		writeJSON(w, 409, map[string]any{"error": map[string]string{"code": "CREDIT_COMMAND_STATE", "message": "Lệnh đã được xử lý bởi một thao tác khác."}, "command": current})
		return
	} else if err != nil {
		// The credit may exist. The command stays `dispatching`; reconcile settles it with the same key.
		slog.Error("credit command outcome not recorded", "command_id", cmd.ID, "error_kind", "finish_command")
		writeError(w, 503, "CREDIT_COMMAND_STATE_NOT_SAVED")
		return
	}
	cmd.Status = status
	if httpStatus > 0 {
		cmd.LastHTTPStatus = &httpStatus
	}
	out := 200
	if status == cmdPendingReconc {
		out = 202
	}
	writeJSON(w, out, map[string]any{"command": cmd, "outcome": event})
}

// classifyGrant maps what usage-service answered to the command state.
//
// `rejected` is final (the tenant may then get a NEW command with a new key), so it is only safe when the
// grant provably did not commit: a clear 4xx on the FIRST dispatch. It is never produced when it would be a
// guess:
//   - a RECONCILE answers about a grant that may already have committed (the first attempt was
//     ambiguous). A refusal now (bad secret, a validation change, a missing route) proves nothing about the
//     ledger, so the command stays pending_reconciliation (event `failed`) until an operator checks the ledger;
//   - 409 means the key already exists with other content, i.e. a credit exists.
//
// Anything that may have committed (timeout, 5xx, 408/429, no answer) is ambiguous.
func classifyGrant(httpStatus int, replayed bool, err error, reconcile bool) (status, event string) {
	switch {
	case err == nil && httpStatus == http.StatusOK && replayed:
		return cmdReplayed, "replayed"
	case err == nil && httpStatus == http.StatusOK:
		return cmdGranted, "granted"
	case httpStatus == http.StatusConflict:
		return cmdPendingReconc, "ambiguous"
	case httpStatus >= 400 && httpStatus < 500 && httpStatus != http.StatusRequestTimeout && httpStatus != http.StatusTooManyRequests:
		if reconcile {
			return cmdPendingReconc, "failed"
		}
		return cmdRejected, "rejected"
	default:
		return cmdPendingReconc, "ambiguous"
	}
}

func grantDetail(err error) string {
	if err == nil {
		return ""
	}
	// A fixed-word cause only: never the provider's text or an address.
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "request_failed"
}

// ---- usage-service client --------------------------------------------------------------------

type usageClient struct {
	baseURL string
	secret  string
	client  *http.Client
}

func newUsageClient(baseURL, secret string) *usageClient {
	return &usageClient{baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), secret: strings.TrimSpace(secret),
		client: &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			// The internal secret never goes through an environment proxy (HTTPS_PROXY).
			Transport: &http.Transport{Proxy: nil}}}
}

func (c *usageClient) Grant(ctx context.Context, g grantRequest) (int, bool, error) {
	body, err := json.Marshal(map[string]any{
		"available_at": g.AvailableAt, "expires_at": g.ExpiresAt,
		"tenant_id": g.TenantID, "amount_ms": g.AmountMS, "actor_id": g.Actor, "reason": g.Reason,
		"grant_key": g.Key, "basis_source": "admin_grant", "basis_ref": g.Ref,
	})
	if err != nil {
		return 0, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/v1/live-credits/grants", bytes.NewReader(body))
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, false, fmt.Errorf("credit grant request: %w", err)
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, false, nil
	}
	if readErr != nil {
		return resp.StatusCode, false, fmt.Errorf("credit grant reply: %w", readErr)
	}
	type grantReply struct {
		Replayed  *bool  `json:"replayed"`
		BalanceMS *int64 `json:"balance_ms"`
	}
	var reply struct {
		grantReply
		Data grantReply `json:"data"`
	}
	// A 200 that is not the usage-service grant answer (proxy page, error JSON, `{}`) proves no ledger grant.
	err = json.Unmarshal(data, &reply)
	got := reply.grantReply
	if got.Replayed == nil {
		got = reply.Data
	}
	if err != nil || got.Replayed == nil || got.BalanceMS == nil {
		return resp.StatusCode, false, errors.New("credit grant reply is not a grant answer")
	}
	return resp.StatusCode, *got.Replayed, nil
}

func (c *usageClient) TenantSummary(ctx context.Context, tenantID string) (creditSummary, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/v1/live-credits/tenants/"+url.PathEscape(tenantID)+"/summary", nil)
	if err != nil {
		return creditSummary{}, err
	}
	req.Header.Set("X-Livento-Internal-Secret", c.secret)
	resp, err := c.client.Do(req)
	if err != nil {
		return creditSummary{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return creditSummary{}, fmt.Errorf("usage-service answered HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return creditSummary{}, err
	}
	var s struct {
		creditSummary
		Data *creditSummary `json:"data"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return creditSummary{}, err
	}
	if s.Data != nil {
		return *s.Data, nil
	}
	return s.creditSummary, nil
}

// ---- Postgres --------------------------------------------------------------------------------

const commandColumns = `id::text, tenant_id::text, amount_ms, reason, status, created_by, last_http_status, created_at, updated_at, grant_key, expires_at, grant_available_at, validity_seconds`

func scanCommand(row pgx.Row) (creditCommand, error) {
	var c creditCommand
	err := row.Scan(&c.ID, &c.TenantID, &c.AmountMS, &c.Reason, &c.Status, &c.CreatedBy, &c.LastHTTPStatus, &c.CreatedAt, &c.UpdatedAt, &c.GrantKey, &c.ExpiresAt, &c.GrantAvailableAt, &c.ValiditySeconds)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, errCommandNotFound
	}
	c.Minutes = c.AmountMS / 60_000
	return c, err
}

func (p *pgRepository) commandsPool() (*pgxpool.Pool, error) {
	if p.commands == nil {
		return nil, errors.New("credit commands unavailable")
	}
	return p.commands, nil
}

func (p *pgRepository) CreateCreditCommand(ctx context.Context, tenantID string, amountMS int64, reason, operator string) (creditCommand, bool, error) {
	// The unresolved command may be resolved between the unique conflict and the re-select: try again once.
	return p.CreateCreditCommandWithExpiry(ctx, tenantID, amountMS, reason, operator, nil)
}

func commandAvailableAt(c creditCommand) *time.Time {
	if c.ExpiresAt == nil {
		return nil
	}
	return c.GrantAvailableAt
}

func (p *pgRepository) CreateCreditCommandWithExpiry(ctx context.Context, tenantID string, amountMS int64, reason, operator string, expiry *time.Time) (creditCommand, bool, error) {
	return p.createCreditCommandTimed(ctx, tenantID, amountMS, reason, operator, expiry, nil)
}
func (p *pgRepository) CreateTrialCreditCommand(ctx context.Context, tenantID, reason, operator string) (creditCommand, bool, error) {
	seconds := int64(defaultTrialValidity / time.Second)
	return p.createCreditCommandTimed(ctx, tenantID, 600000, reason, operator, nil, &seconds)
}
func (p *pgRepository) createCreditCommandTimed(ctx context.Context, tenantID string, amountMS int64, reason, operator string, expiry *time.Time, validity *int64) (creditCommand, bool, error) {
	cmd, created, err := p.createCreditCommandOnce(ctx, tenantID, amountMS, reason, operator, expiry, validity)
	if errors.Is(err, errCommandNotFound) {
		return p.createCreditCommandOnce(ctx, tenantID, amountMS, reason, operator, expiry, validity)
	}
	return cmd, created, err
}

func (p *pgRepository) createCreditCommandOnce(ctx context.Context, tenantID string, amountMS int64, reason, operator string, expiry *time.Time, validity *int64) (creditCommand, bool, error) {
	pool, err := p.commandsPool()
	if err != nil {
		return creditCommand{}, false, err
	}
	id := uuid.NewString()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return creditCommand{}, false, err
	}
	defer tx.Rollback(ctx)
	cmd, err := scanCommand(tx.QueryRow(ctx, `
		INSERT INTO platform_admin_credit_commands (id, tenant_id, amount_ms, reason, grant_key, created_by, expires_at, validity_seconds)
		VALUES ($1::uuid, $2::uuid, $3, $4, 'admin:' || $1::text, $5, $6, $7)
		RETURNING `+commandColumns, id, tenantID, amountMS, reason, operator, expiry, validity))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "23503": // the tenant does not exist
				return creditCommand{}, false, errTenantNotFound
			case "23505": // the tenant already has one unresolved command: return it
				_ = tx.Rollback(ctx)
				existing, getErr := scanCommand(pool.QueryRow(ctx, `
					SELECT `+commandColumns+` FROM platform_admin_credit_commands
					WHERE tenant_id = $1::uuid AND status IN ('draft','dispatching','pending_reconciliation')`, tenantID))
				return existing, false, getErr
			}
		}
		return creditCommand{}, false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_admin_credit_command_events (command_id, operator, event) VALUES ($1::uuid, $2, 'created')`, id, operator); err != nil {
		return creditCommand{}, false, err
	}
	return cmd, true, tx.Commit(ctx)
}

func (p *pgRepository) GetCreditCommand(ctx context.Context, id string) (creditCommand, error) {
	pool, err := p.commandsPool()
	if err != nil {
		return creditCommand{}, err
	}
	return scanCommand(pool.QueryRow(ctx, `SELECT `+commandColumns+` FROM platform_admin_credit_commands WHERE id = $1::uuid`, id))
}

func (p *pgRepository) ListCreditCommands(ctx context.Context, tenantID, status string, limit int) ([]creditCommand, error) {
	pool, err := p.commandsPool()
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `
		SELECT `+commandColumns+` FROM platform_admin_credit_commands
		WHERE ($1 = '' OR tenant_id = $1::uuid) AND ($2 = '' OR status = $2)
		ORDER BY created_at DESC LIMIT $3`, tenantID, status, limit)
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

func (p *pgRepository) transition(ctx context.Context, id, operator, event string, allowed []string, to string) (creditCommand, error) {
	pool, err := p.commandsPool()
	if err != nil {
		return creditCommand{}, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return creditCommand{}, err
	}
	defer tx.Rollback(ctx)
	cmd, err := scanCommand(tx.QueryRow(ctx, `SELECT `+commandColumns+` FROM platform_admin_credit_commands WHERE id = $1::uuid FOR UPDATE`, id))
	if err != nil {
		return cmd, err
	}
	ok := false
	for _, s := range allowed {
		ok = ok || cmd.Status == s
	}
	if event == "reconcile_requested" && cmd.Status == cmdDispatching && time.Since(cmd.UpdatedAt) < dispatchStaleAfter {
		ok = false
	}
	if !ok {
		return cmd, errCommandState
	}
	if to != "" && to != cmd.Status {
		if _, err := tx.Exec(ctx, `UPDATE platform_admin_credit_commands SET status = $2, updated_at = now(),
 grant_available_at=CASE WHEN status='draft' AND $2='dispatching' THEN CURRENT_TIMESTAMP ELSE grant_available_at END,
 expires_at=CASE WHEN status='draft' AND $2='dispatching' AND validity_seconds IS NOT NULL THEN CURRENT_TIMESTAMP + make_interval(secs=>validity_seconds::double precision) ELSE expires_at END
 WHERE id = $1::uuid`, id, to); err != nil {
			return cmd, err
		}
		cmd.Status = to
		if err := tx.QueryRow(ctx, `SELECT expires_at,grant_available_at FROM platform_admin_credit_commands WHERE id=$1::uuid`, id).Scan(&cmd.ExpiresAt, &cmd.GrantAvailableAt); err != nil {
			return cmd, err
		}
	}
	if event == "reconcile_requested" {
		// The monotonic fence (see migration 000056): once set, the command can never be closed as rejected.
		if _, err := tx.Exec(ctx, `UPDATE platform_admin_credit_commands SET reconcile_requested_at = COALESCE(reconcile_requested_at, now()) WHERE id = $1::uuid`, id); err != nil {
			return cmd, err
		}
	}
	// The durable record comes with the state change, in ONE transaction: no event, no call.
	if _, err := tx.Exec(ctx, `INSERT INTO platform_admin_credit_command_events (command_id, operator, event) VALUES ($1::uuid, $2, $3)`, id, operator, event); err != nil {
		return cmd, err
	}
	return cmd, tx.Commit(ctx)
}

func (p *pgRepository) BeginDispatch(ctx context.Context, id, operator string) (creditCommand, error) {
	return p.transition(ctx, id, operator, "dispatch_requested", []string{cmdDraft}, cmdDispatching)
}

// BeginReconcile: a pending_reconciliation command can always be reconciled; a `dispatching` one only when
// it is stale (a crash after the grant), never while its dispatch may still be in flight.
func (p *pgRepository) BeginReconcile(ctx context.Context, id, operator string) (creditCommand, error) {
	return p.transition(ctx, id, operator, "reconcile_requested", []string{cmdDispatching, cmdPendingReconc}, "")
}

func (p *pgRepository) FinishCreditCommand(ctx context.Context, id, operator, status, event string, httpStatus int, detail string) error {
	pool, err := p.commandsPool()
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var http, detailArg any
	if httpStatus > 0 {
		http = httpStatus
	}
	if detail != "" {
		detailArg = detail
	}
	// Lock the row first: under READ COMMITTED the guarded UPDATE below then gets a fresh snapshot and
	// sees any reconcile_requested event committed while it waited.
	var locked string
	if err := tx.QueryRow(ctx, `SELECT status FROM platform_admin_credit_commands WHERE id = $1::uuid FOR UPDATE`, id).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errCommandNotFound
		}
		return err
	}
	// Guarded: only an unresolved command can be resolved, so a late outcome never overwrites a resolved
	// one. `rejected` (final, unblocks the tenant) is additionally only allowed for a command that was
	// never reconciled: once a reconcile ran, the first attempt may have committed.
	command, err := tx.Exec(ctx, `
		UPDATE platform_admin_credit_commands SET status = $2, last_http_status = $3, updated_at = now()
		WHERE id = $1::uuid AND status IN ('dispatching','pending_reconciliation')
		  AND ($2 <> 'rejected' OR (status = 'dispatching' AND reconcile_requested_at IS NULL))`,
		id, status, http)
	if err != nil {
		return err
	}
	if command.RowsAffected() != 1 {
		return errCommandState
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_admin_credit_command_events (command_id, operator, event, http_status, detail) VALUES ($1::uuid, $2, $3, $4, $5)`,
		id, operator, event, http, detailArg); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// validateCommandsRole mirrors validateSettingsRole: the DSN must be a login that is a member of the
// dedicated group role and has nothing beyond it (no superuser, no ownership, no DELETE/TRUNCATE, no
// other table, no SECURITY DEFINER function).
func validateCommandsRole(ctx context.Context, p *pgxpool.Pool) error {
	var safe bool
	err := p.QueryRow(ctx, `WITH r AS (SELECT * FROM pg_roles WHERE rolname=current_user)
 SELECT NOT (rolsuper OR rolbypassrls OR rolcreaterole OR rolcreatedb OR rolreplication)
 AND current_user=session_user
 AND pg_has_role(current_user,'platform_admin_commands_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16),'USAGE')
 AND NOT EXISTS (SELECT 1 FROM pg_roles x WHERE x.oid<>r.oid
  AND x.rolname<>'platform_admin_commands_' || left(encode(sha256(convert_to(current_database(),'UTF8')),'hex'),16)
  AND pg_has_role(current_user,x.oid,'MEMBER'))
 AND NOT EXISTS (SELECT 1 FROM pg_namespace n WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'
  AND (has_schema_privilege(current_user,n.oid,'CREATE') OR n.nspowner=r.oid))
 AND NOT has_database_privilege(current_user,current_database(),'CREATE')
 AND has_table_privilege(current_user,'platform_admin_credit_commands','SELECT')
 AND has_table_privilege(current_user,'platform_admin_credit_commands','INSERT')
 AND has_table_privilege(current_user,'platform_admin_credit_commands','UPDATE')
 AND has_table_privilege(current_user,'platform_admin_credit_command_events','SELECT')
 AND has_table_privilege(current_user,'platform_admin_credit_command_events','INSERT')
 AND has_sequence_privilege(current_user,'platform_admin_credit_command_events_id_seq','USAGE')
 AND NOT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
  WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%' AND c.relkind IN ('r','v','m','p','f','S') AND (
   c.relowner=r.oid OR (c.relkind<>'S' AND has_table_privilege(current_user,c.oid,'DELETE,TRUNCATE,REFERENCES,TRIGGER'))
   OR (c.relkind<>'S' AND (n.nspname<>'public' OR c.relname NOT IN ('platform_admin_credit_commands','platform_admin_credit_command_events'))
       AND has_any_column_privilege(current_user,c.oid,'SELECT,INSERT,UPDATE'))
   OR (n.nspname='public' AND c.relname='platform_admin_credit_command_events' AND has_table_privilege(current_user,c.oid,'UPDATE'))
   OR (c.relkind='S' AND (n.nspname<>'public' OR c.relname<>'platform_admin_credit_command_events_id_seq')
       AND has_sequence_privilege(current_user,c.oid,'USAGE,SELECT,UPDATE'))))
 AND NOT EXISTS (SELECT 1 FROM pg_proc f JOIN pg_namespace n ON n.oid=f.pronamespace
  WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%' AND (f.proowner=r.oid OR (f.prosecdef AND has_function_privilege(current_user,f.oid,'EXECUTE')))) FROM r`).Scan(&safe)
	if err != nil || !safe {
		return errors.New("unsafe credit commands role")
	}
	return nil
}
