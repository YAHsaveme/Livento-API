package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/authoringpolicy"
	"github.com/livento/livento/pkg/executioncontract"
)

// MerchantScriptAuthoringClient is deliberately narrow: it is the only
// authoring surface the tenant-scoped merchant preparation flow may use.
// Provider-wide runtime operator APIs are not part of this facade.
type MerchantScriptAuthoringClient interface {
	CreateMerchantScriptSet(context.Context, map[string]any) (map[string]any, error)
	GetMerchantScriptSet(context.Context, string) (map[string]any, error)
	SaveMerchantDraft(context.Context, string, string, map[string]any) (map[string]any, error)
	SubmitMerchantDraft(context.Context, string, string) (map[string]any, error)
	ApproveMerchantScriptSet(context.Context, string, string, map[string]any) (map[string]any, error)
	StartMerchantGeneration(context.Context, string, map[string]any) (map[string]any, error)
	GetMerchantGeneration(context.Context, string, string) (map[string]any, error)
	CancelMerchantGeneration(context.Context, string, string) (map[string]any, error)
}

type MerchantPreparationManager interface {
	Create(context.Context, string, string) (map[string]any, error)
	Get(context.Context, string, string) (map[string]any, error)
	SaveDrafts(context.Context, string, string, []MerchantDraft) (map[string]any, error)
	Submit(context.Context, string, string, []string) (map[string]any, error)
	Approve(context.Context, string, string, string, []string, map[string]string) (map[string]any, error)
	Bind(context.Context, string, string) (map[string]any, error)
	StartGeneration(context.Context, string, string) (map[string]any, error)
	GetGeneration(context.Context, string, string) (map[string]any, error)
	CancelGeneration(context.Context, string, string) (map[string]any, error)
}

type MerchantDraft struct {
	ProductID   string `json:"product_id"`
	DisplayText string `json:"display_text"`
	SpokenText  string `json:"spoken_text,omitempty"`
	Revision    *int   `json:"revision,omitempty"`
	// Structured save: ordered parts plus the version they were edited from.
	// Mutually exclusive with DisplayText/SpokenText. The client can never
	// declare a part source; Runtime marks changed parts manual.
	Parts             []MerchantDraftPart `json:"parts,omitempty"`
	ExpectedVersionID string              `json:"expected_version_id,omitempty"`
	IdempotencyKey    string              `json:"idempotency_key,omitempty"`
}

type MerchantDraftPart struct {
	PartID      string `json:"part_id,omitempty"`    // empty for a newly added part (server issues it)
	SegmentID   string `json:"segment_id,omitempty"` // empty for a newly added part
	DisplayText string `json:"display_text"`
}

const (
	maxDraftParts     = 200 // matches Runtime
	maxDraftPartRunes = 8000
	maxDraftRunes     = 100000
)

// merchantPartsAuthoringClient is optional so legacy clients/fakes keep
// compiling; a runtime without it reports unavailable for structured saves.
// ASSUMED Runtime route: PUT /api/v1/script-sets/{set}/products/{product}/draft-parts
// body {expected_version_id, parts[{part_id,segment_id?,display_text}], idempotency_key?}.
type merchantPartsAuthoringClient interface {
	SaveMerchantParts(context.Context, string, string, map[string]any) (map[string]any, error)
}

func (d MerchantDraft) structured() bool {
	return len(d.Parts) > 0 || d.ExpectedVersionID != ""
}

// Runtime ids are "script_version:<hex>", "part:<hex>", "segment:<hex>" ("version:" kept for compatibility); plain UUIDs stay accepted.
var runtimeIDPattern = regexp.MustCompile(`^(script_version|version|part|segment):[0-9a-f]{8,64}$`)

func validRuntimeID(id string) bool {
	if runtimeIDPattern.MatchString(id) {
		return true
	}
	_, err := uuid.Parse(id)
	return err == nil
}

// ValidateMerchantDrafts is the request-boundary check shared by the HTTP
// handler and SaveDrafts. A structured save is one product per request so the
// Runtime per-product transaction is the atomicity unit.
func ValidateMerchantDrafts(drafts []MerchantDraft) error {
	for _, d := range drafts {
		if !d.structured() {
			continue
		}
		if len(drafts) != 1 {
			return fmt.Errorf("%w: a structured parts save must contain exactly one product draft", domain.ErrValidation)
		}
		return validateStructuredDraft(d)
	}
	return nil
}

func validateStructuredDraft(d MerchantDraft) error {
	if strings.TrimSpace(d.DisplayText) != "" || strings.TrimSpace(d.SpokenText) != "" || d.Revision != nil {
		return fmt.Errorf("%w: structured draft cannot mix whole-text fields", domain.ErrValidation)
	}
	if !validRuntimeID(d.ExpectedVersionID) {
		return fmt.Errorf("%w: expected_version_id is not a valid version id", domain.ErrValidation)
	}
	if len(d.IdempotencyKey) > 128 {
		return fmt.Errorf("%w: idempotency_key too long", domain.ErrValidation)
	}
	if len(d.Parts) == 0 || len(d.Parts) > maxDraftParts {
		return fmt.Errorf("%w: parts must contain 1..%d entries", domain.ErrValidation, maxDraftParts)
	}
	seen := map[string]struct{}{}
	total := 0
	for _, part := range d.Parts {
		if part.PartID != "" {
			if !validRuntimeID(part.PartID) {
				return fmt.Errorf("%w: part_id is not a valid part id", domain.ErrValidation)
			}
			if _, dup := seen[part.PartID]; dup {
				return fmt.Errorf("%w: duplicate part_id", domain.ErrValidation)
			}
			seen[part.PartID] = struct{}{}
		}
		if part.SegmentID != "" {
			// Legacy parts carry segment_id with part_id null: segment_id stands alone.
			if !validRuntimeID(part.SegmentID) {
				return fmt.Errorf("%w: segment_id is not a valid segment id", domain.ErrValidation)
			}
		}
		n := utf8.RuneCountInString(part.DisplayText)
		if strings.TrimSpace(part.DisplayText) == "" || n > maxDraftPartRunes || !utf8.ValidString(part.DisplayText) {
			return fmt.Errorf("%w: part text must be non-empty valid text up to %d characters", domain.ErrValidation, maxDraftPartRunes)
		}
		if total += n; total > maxDraftRunes {
			return fmt.Errorf("%w: draft text too long", domain.ErrValidation)
		}
	}
	return nil
}

// OrderCodeSource reads a session's order-by-comment settings (satisfied by domain.OrderTrackingRepository).
type OrderCodeSource interface {
	GetOrderSettings(ctx context.Context, tenantID, sessionID string, now time.Time) (domain.OrderSettingsView, error)
}

type MerchantPreparationOptions struct {
	// OrderCodes is nil when "chốt qua comment" is off on this deployment: scripts then carry no order code.
	OrderCodes         OrderCodeSource
	MaxProducts        int
	ClaimsPerProduct   int
	VariantsPerProduct int
	Clock              func() time.Time
	// Readiness triggers stream-service READY verification after a bind.
	Readiness StreamRuntimeNotifier
	// GenerationTargetSeconds is the per-product script length requested from
	// Runtime (Runtime accepts 60..7200). Default 360.
	GenerationTargetSeconds int
	// Includes the initial generation; repeated clicks on a running batch reuse it.
	GenerationMaxRuns int
	Policy            authoringpolicy.Reader
}

type merchantPreparationManager struct {
	contextRepo domain.AIContextRepository
	control     domain.AIRuntimeControlUsecase
	sessions    domain.AIRuntimeSessionRepository
	authoring   MerchantScriptAuthoringClient
	opts        MerchantPreparationOptions
	genMu       sync.Mutex
	genLocks    map[string]*generationLock
}

func NewMerchantPreparationManager(
	contextRepo domain.AIContextRepository,
	control domain.AIRuntimeControlUsecase,
	sessions domain.AIRuntimeSessionRepository,
	authoring MerchantScriptAuthoringClient,
	opts MerchantPreparationOptions,
) MerchantPreparationManager {
	if opts.MaxProducts <= 0 {
		opts.MaxProducts = 20
	}
	if opts.ClaimsPerProduct <= 0 {
		opts.ClaimsPerProduct = 40
	}
	if opts.VariantsPerProduct <= 0 {
		opts.VariantsPerProduct = 20
	}
	if opts.GenerationTargetSeconds < 60 || opts.GenerationTargetSeconds > 7200 {
		opts.GenerationTargetSeconds = 360
	}
	if opts.GenerationMaxRuns <= 0 {
		opts.GenerationMaxRuns = 3
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time {
			return time.Now().UTC()
		}
	}
	return &merchantPreparationManager{
		contextRepo: contextRepo, control: control, sessions: sessions,
		authoring: authoring, opts: opts,
	}
}

func (m *merchantPreparationManager) Create(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	if err := m.ready(); err != nil {
		return nil, err
	}
	defer m.lockGeneration(tenantID, sessionID)()
	products, err := m.products(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if len(products) == 0 {
		return nil, fmt.Errorf("%w: at least one approved product is required", domain.ErrValidation)
	}
	for _, product := range products {
		if product.CurrentPrice != nil && !isVNDCurrency(product.CurrentPrice.Currency) {
			return nil, fmt.Errorf("%w: product %s uses unsupported currency %q", domain.ErrValidation, product.ID, product.CurrentPrice.Currency)
		}
	}
	if err := m.requireAuthorable(ctx, tenantID, sessionID); err != nil {
		return nil, err
	}
	if err := m.dropPreLiveBinding(ctx, tenantID, sessionID); err != nil {
		return nil, err
	}
	facts, factsVersion, promotionVersion, validUntil, err := merchantFacts(products, m.opts.Clock())
	if err != nil {
		return nil, err
	}
	m.addOrderCodes(ctx, tenantID, sessionID, facts)
	productIDs := make([]string, 0, len(products))
	for _, product := range products {
		productIDs = append(productIDs, product.ID)
	}
	// Owner order (session-products display_order) is the script order; never sort.
	created, err := m.authoring.CreateMerchantScriptSet(ctx, map[string]any{
		"name":              "Livento merchant preparation " + sessionID,
		"transition_policy": "ORDER_AWARE",
		"product_ids":       productIDs,
		"brief": map[string]any{
			"title":                 "Livento merchant preparation",
			"tenant_id":             tenantID,
			"business_session_id":   sessionID,
			"fact_source":           "livento_approved_product_catalog",
			"product_facts_version": factsVersion,
			"promotion_version":     promotionVersion,
			"facts_valid_until":     validUntil,
			"product_facts":         facts,
		},
	})
	if err != nil {
		return nil, err
	}
	if err := verifyMerchantScope(created, tenantID, sessionID); err != nil {
		return nil, err
	}
	if m.sessions != nil {
		if err := m.persistPreparation(ctx, tenantID, sessionID, created["id"], merchantFactsFingerprint(productIDs, facts, factsVersion)); err != nil {
			return nil, fmt.Errorf("persist merchant preparation: %w", err)
		}
	}
	return created, nil
}

// persistPreparation needs only the stream session (the store row references it), not the runtime row. It adopts a
// legacy session first: the upsert must not create a row that hides the budgets spent in the old metadata. The facts
// fingerprint rides in the same upsert as the pointer, so a new script set never keeps the previous one's fingerprint.
func (m *merchantPreparationManager) persistPreparation(ctx context.Context, tenantID, sessionID string, scriptSetID any, fingerprint map[string]any) error {
	store, err := m.scriptStore()
	if err != nil {
		return err
	}
	if _, err := store.AdoptLegacyScriptPreparation(ctx, tenantID, sessionID); err != nil {
		return err
	}
	return store.MergeScriptPreparation(ctx, tenantID, sessionID, map[string]any{
		"merchant_preparation":      map[string]any{"script_set_id": scriptSetID, "tenant_id": tenantID, "business_session_id": sessionID},
		merchantFactsFingerprintKey: fingerprint,
	})
}

// Get needs no runtime row: the script lives in the per-session store, so it is readable at draft. A stream that does
// not exist (or belongs to another tenant) has no store row either and answers ErrAIRuntimeSessionNotFound.
// facts_changed tells the screen the approved text no longer matches the catalog (a price, discount, claim or the
// product list changed), so it can say so and offer the refresh before the owner hits a refused connect.
func (m *merchantPreparationManager) Get(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	set, state, err := m.getWithState(ctx, tenantID, sessionID)
	if err != nil {
		return set, err
	}
	if drift, driftErr := m.factsDrift(ctx, tenantID, sessionID, state); driftErr == nil && drift == factsBlockingChange && set != nil {
		set["facts_changed"] = true
	}
	return set, nil
}

// getWithState also returns the stored script state, for callers that read the facts fingerprint.
func (m *merchantPreparationManager) getWithState(ctx context.Context, tenantID, sessionID string) (map[string]any, map[string]any, error) {
	if err := m.ready(); err != nil {
		return nil, nil, err
	}
	state, _, err := m.scriptState(ctx, tenantID, sessionID)
	if err != nil {
		return nil, nil, err
	}
	preparation, ok := state["merchant_preparation"].(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("%w: merchant preparation was not created", domain.ErrAIRuntimeSessionNotFound)
	}
	scriptSetID, _ := preparation["script_set_id"].(string)
	if strings.TrimSpace(scriptSetID) == "" {
		return nil, nil, fmt.Errorf("%w: merchant preparation script set is missing", domain.ErrAIRuntimeSessionNotFound)
	}
	set, err := m.authoring.GetMerchantScriptSet(ctx, scriptSetID)
	if err != nil {
		return nil, nil, err
	}
	if err := verifyMerchantScope(set, tenantID, sessionID); err != nil {
		return nil, nil, err
	}
	return set, state, nil
}

func (m *merchantPreparationManager) SaveDrafts(ctx context.Context, tenantID, sessionID string, drafts []MerchantDraft) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if len(drafts) == 0 {
		return nil, fmt.Errorf("%w: at least one draft is required", domain.ErrValidation)
	}
	allowed := scriptSetProducts(set)
	if err := ValidateMerchantDrafts(drafts); err != nil {
		return nil, err
	}
	// Validate every draft before the first Runtime write.
	for _, draft := range drafts {
		if _, ok := allowed[draft.ProductID]; !ok {
			return nil, fmt.Errorf("%w: draft product and text must be present in this preparation", domain.ErrValidation)
		}
		if !draft.structured() {
			if strings.TrimSpace(draft.DisplayText) == "" {
				return nil, fmt.Errorf("%w: draft product and text must be present in this preparation", domain.ErrValidation)
			}
			continue
		}
		// No stale check here: Runtime is the only place that fences the version
		// and replays a receipt, so a retry after a lost response must reach it.
	}
	for _, draft := range drafts {
		if draft.structured() {
			if err := m.saveParts(ctx, set, draft); err != nil {
				return nil, err
			}
			continue
		}
		body := map[string]any{"display_text": draft.DisplayText}
		if strings.TrimSpace(draft.SpokenText) != "" {
			body["spoken_text"] = draft.SpokenText // absent: Runtime compiles it from display_text
		}
		if draft.Revision != nil {
			body["revision"] = *draft.Revision
		}
		if _, err := m.authoring.SaveMerchantDraft(ctx, fmt.Sprint(set["id"]), draft.ProductID, body); err != nil {
			return nil, err
		}
	}
	return m.Get(ctx, tenantID, sessionID)
}

func (m *merchantPreparationManager) saveParts(ctx context.Context, set map[string]any, draft MerchantDraft) error {
	client, ok := m.authoring.(merchantPartsAuthoringClient)
	if !ok {
		return domain.ErrAIRuntimeUnavailable
	}
	parts := make([]map[string]any, 0, len(draft.Parts))
	for _, part := range draft.Parts {
		entry := map[string]any{"display_text": part.DisplayText}
		if part.PartID != "" {
			entry["part_id"] = part.PartID
		}
		if part.SegmentID != "" {
			entry["segment_id"] = part.SegmentID
		}
		parts = append(parts, entry)
	}
	setID := fmt.Sprint(set["id"])
	body := map[string]any{"expected_version_id": draft.ExpectedVersionID, "parts": parts}
	if draft.IdempotencyKey != "" {
		sum := sha256.Sum256([]byte(setID + "|" + draft.ProductID + "|" + draft.ExpectedVersionID + "|" + draft.IdempotencyKey))
		body["idempotency_key"] = "mps-" + hex.EncodeToString(sum[:])
	}
	_, err := client.SaveMerchantParts(ctx, setID, draft.ProductID, body)
	return err
}

func (m *merchantPreparationManager) Submit(ctx context.Context, tenantID, sessionID string, productIDs []string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if len(productIDs) == 0 {
		return nil, fmt.Errorf("%w: at least one product is required", domain.ErrValidation)
	}
	allowed := scriptSetProducts(set)
	for _, productID := range productIDs {
		if _, ok := allowed[productID]; !ok {
			return nil, fmt.Errorf("%w: product is not in this preparation", domain.ErrValidation)
		}
		if _, err := m.authoring.SubmitMerchantDraft(ctx, fmt.Sprint(set["id"]), productID); err != nil {
			return nil, err
		}
	}
	return m.Get(ctx, tenantID, sessionID)
}

func (m *merchantPreparationManager) Approve(ctx context.Context, tenantID, sessionID, actorID string, productIDs []string, versionIDs map[string]string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(actorID) == "" || len(productIDs) == 0 {
		return nil, fmt.Errorf("%w: authenticated human actor and products are required", domain.ErrValidation)
	}
	allowed := scriptSetProducts(set)
	for _, productID := range productIDs {
		if _, ok := allowed[productID]; !ok || strings.TrimSpace(versionIDs[productID]) == "" {
			return nil, fmt.Errorf("%w: approval version must belong to this preparation", domain.ErrValidation)
		}
	}
	if _, err := m.authoring.ApproveMerchantScriptSet(ctx, fmt.Sprint(set["id"]), actorID, map[string]any{
		"product_ids": productIDs, "version_ids": versionIDs,
	}); err != nil {
		return nil, err
	}
	return m.Get(ctx, tenantID, sessionID)
}

func (m *merchantPreparationManager) Bind(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	// Same lock as Create: a bind that read the old set must not land after Create dropped its binding.
	defer m.lockGeneration(tenantID, sessionID)()
	set, state, err := m.getWithState(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	return m.bindSet(ctx, tenantID, sessionID, set, state)
}

// bindSet refuses a script whose product facts changed since it was created, then binds it to the active generation.
func (m *merchantPreparationManager) bindSet(ctx context.Context, tenantID, sessionID string, set, state map[string]any) (map[string]any, error) {
	if err := m.requireFactsUnchanged(ctx, tenantID, sessionID, state); err != nil {
		return nil, err
	}
	result, err := m.control.BindScriptSet(ctx, tenantID, sessionID, domain.AIRuntimeScriptSetBindingRequest{
		ScriptSetID: fmt.Sprint(set["id"]), TenantID: tenantID, BusinessSessionID: sessionID,
	})
	if err != nil {
		return nil, err
	}
	if err := m.recordApprovedBinding(ctx, tenantID, sessionID, set, result); err != nil {
		return nil, err
	}
	return result, nil
}

// recordApprovedBinding stores server-side evidence that the current P0
// execution generation carries this approved binding (C-SESSION-PREP-001),
// then triggers stream-service's own READY verification. Legacy runtimes have
// no execution generation and record nothing.
func (m *merchantPreparationManager) recordApprovedBinding(ctx context.Context, tenantID, sessionID string, set, receipt map[string]any) error {
	if m.sessions == nil {
		return fmt.Errorf("%w: runtime session metadata unavailable", domain.ErrAIRuntimeUnavailable)
	}
	session, err := m.sessions.GetRuntimeSession(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return nil
	}
	// Runtime must still hold exactly this generation; GetExecution rejects a
	// stale or replaced one before any evidence is written for it.
	execution, ok := m.control.(interface {
		GetExecution(context.Context, string, string) (executioncontract.State, executioncontract.Capabilities, error)
	})
	if !ok {
		return fmt.Errorf("%w: execution state unavailable", domain.ErrAIRuntimeUnavailable)
	}
	if _, _, err := execution.GetExecution(ctx, tenantID, sessionID); err != nil {
		return err
	}
	versions, err := approvedBindingVersions(set, receipt)
	if err != nil {
		return err
	}
	recorded, err := m.sessions.MergeRuntimeSessionMetadata(ctx, tenantID, sessionID, map[string]any{
		executioncontract.MerchantBindingKey: map[string]any{
			"generation":         identity.Generation,
			"runtime_session_id": identity.RuntimeSessionID,
			"script_set_id":      fmt.Sprint(set["id"]),
			"approved_versions":  versions,
			"bound_at":           m.opts.Clock().UTC().Format(time.RFC3339Nano),
		},
	})
	if err != nil {
		return fmt.Errorf("persist approved merchant binding: %w", err)
	}
	// The binding is durable. A failed trigger is not retried automatically;
	// a re-bind, a redelivered prepare event or Owner/Admin READY re-runs the
	// same server-side verification.
	if err := confirmMerchantReadiness(ctx, m.opts.Readiness, recorded); err != nil {
		slog.Default().WarnContext(ctx, "merchant readiness trigger failed; binding recorded",
			"stream_session_id", sessionID, "generation", identity.Generation, "error", sanitizeRuntimeError(err))
	}
	return nil
}

// approvedBindingVersions accepts only a receipt in which every bound product
// belongs to this preparation and carries its Runtime-approved version.
func approvedBindingVersions(set, receipt map[string]any) (map[string]string, error) {
	binding, _ := receipt["binding"].(map[string]any)
	products, _ := binding["products"].([]any)
	allowed := scriptSetProducts(set)
	versions := make(map[string]string, len(products))
	for _, raw := range products {
		product, _ := raw.(map[string]any)
		productID, _ := product["product_id"].(string)
		version, _ := product["approved_version_id"].(string)
		if _, ok := allowed[productID]; !ok || strings.TrimSpace(version) == "" {
			return nil, fmt.Errorf("%w: binding receipt contains an unapproved or foreign product", domain.ErrValidation)
		}
		versions[productID] = version
	}
	if len(versions) == 0 {
		return nil, fmt.Errorf("%w: binding receipt contains no approved product", domain.ErrValidation)
	}
	return versions, nil
}

func (m *merchantPreparationManager) ready() error {
	if m == nil || m.contextRepo == nil || m.control == nil || m.authoring == nil {
		return fmt.Errorf("%w: merchant preparation is unavailable", domain.ErrAIRuntimeUnavailable)
	}
	return nil
}

func (m *merchantPreparationManager) products(ctx context.Context, tenantID, sessionID string) ([]domain.AIProductContext, error) {
	products, err := m.contextRepo.ListProductsForAIContext(ctx, domain.AIProductContextQuery{
		TenantID: tenantID, SessionID: sessionID, Limit: m.opts.MaxProducts,
		ClaimsPerProduct: m.opts.ClaimsPerProduct, VariantsPerProduct: m.opts.VariantsPerProduct,
		ClaimsInCreationOrder: true,
	})
	if err != nil {
		return nil, fmt.Errorf("load approved Livento product context: %w", err)
	}
	return products, nil
}

// addOrderCodes puts each product's order-by-comment code into its facts entry so the Runtime CTA can invite
// viewers to comment "Chốt CODE 1". Only codes of an enabled, still-accepting session setting are sent.
//
// It runs AFTER merchantFacts, on purpose: product_facts_version is the approval fingerprint (the Runtime hashes
// the version string, not the map), and codes stay editable until the session is live. Keeping the code out of
// the hash means changing a code never invalidates an approved script. The cost: a script generated with code
// A still says A if the owner later changes it to B, so codes must be saved before the script is created.
// A failed read must not block script generation: log and continue without codes.
func (m *merchantPreparationManager) addOrderCodes(ctx context.Context, tenantID, sessionID string, facts map[string]map[string]any) {
	if m.opts.OrderCodes == nil {
		return
	}
	view, err := m.opts.OrderCodes.GetOrderSettings(ctx, tenantID, sessionID, m.opts.Clock())
	if err != nil {
		slog.Default().WarnContext(ctx, "order codes unavailable; scripts are generated without them",
			"stream_session_id", sessionID, "error", sanitizeRuntimeError(err))
		return
	}
	if !view.Enabled {
		return
	}
	for _, c := range view.Codes {
		if entry, ok := facts[c.ProductID]; ok && c.Accepting && strings.TrimSpace(c.Code) != "" {
			entry["order_code"] = strings.TrimSpace(c.Code)
		}
	}
}

func merchantFacts(products []domain.AIProductContext, now time.Time) (map[string]map[string]any, string, string, string, error) {
	facts := make(map[string]map[string]any, len(products))
	promotions := make(map[string]any)
	validUntil := time.Time{}
	for _, product := range products {
		if strings.TrimSpace(product.ID) == "" || strings.TrimSpace(product.Name) == "" {
			return nil, "", "", "", fmt.Errorf("%w: product identity and name are required", domain.ErrValidation)
		}
		entry := map[string]any{
			"product_name":   product.Name,
			"source":         "livento_approved_product_catalog",
			"source_version": stableVersion(product),
			"allowed_claims": merchantClaims(product),
		}
		if byType := merchantClaimsByType(product); len(byType) > 0 {
			entry["claims_by_type"] = byType
		}
		if info := merchantProductInfo(product); len(info) > 0 {
			entry["product_info"] = info
		}
		if product.CurrentPrice != nil {
			if !isVNDCurrency(product.CurrentPrice.Currency) {
				return nil, "", "", "", fmt.Errorf("%w: product %s uses unsupported currency", domain.ErrValidation, product.ID)
			}
			if amount := strings.TrimSpace(product.CurrentPrice.Amount); amount != "" {
				entry["prices"] = []string{amount + " VND"}
			}
		}
		if product.CurrentInventory != nil {
			inventory := map[string]any{"source": product.CurrentInventory.Source}
			if product.CurrentInventory.AvailableQuantity != nil {
				inventory["available_quantity"] = *product.CurrentInventory.AvailableQuantity
			}
			if product.CurrentInventory.CapturedAt != nil {
				inventory["captured_at"] = product.CurrentInventory.CapturedAt.UTC().Format(time.RFC3339)
			}
			entry["inventory"] = inventory
		}
		if promotion := product.LivePromotion; promotion != nil && strings.TrimSpace(promotion.PromotionText) != "" && promotion.PromotionValidUntil != nil && promotion.PromotionValidUntil.After(now) {
			until := promotion.PromotionValidUntil.UTC()
			entry["discounts"] = []string{promotion.PromotionText}
			entry["promotion"] = map[string]any{"text": promotion.PromotionText, "valid_until": until.Format(time.RFC3339)}
			promotions[product.ID] = entry["promotion"]
			if validUntil.IsZero() || until.Before(validUntil) {
				validUntil = until
			}
		}
		facts[product.ID] = entry
	}
	return facts, "sha256:" + stableVersion(facts), "sha256:" + stableVersion(promotions), formatOptionalTime(validUntil), nil
}

func merchantClaims(product domain.AIProductContext) []string {
	claims := make([]string, 0, len(product.Claims))
	for _, claim := range product.Claims {
		if text := strings.TrimSpace(claim.Text); text != "" {
			claims = append(claims, text)
		}
	}
	if len(claims) == 0 && strings.TrimSpace(product.AISummary) != "" {
		claims = append(claims, product.AISummary)
	}
	sort.Strings(claims)
	return claims
}

// merchantClaimsByType groups approved claim texts by claim_type, keeping the
// repository order (creation order) and dropping empty or duplicate texts.
func merchantClaimsByType(product domain.AIProductContext) map[string][]string {
	out := map[string][]string{}
	seen := map[[2]string]struct{}{}
	for _, claim := range product.Claims {
		text := strings.TrimSpace(claim.Text)
		kind := strings.TrimSpace(claim.ClaimType)
		if kind == "" {
			kind = "feature"
		}
		if text == "" {
			continue
		}
		if _, dup := seen[[2]string{kind, text}]; dup {
			continue
		}
		seen[[2]string{kind, text}] = struct{}{}
		out[kind] = append(out[kind], text)
	}
	return out
}

func merchantProductInfo(product domain.AIProductContext) map[string]string {
	info := map[string]string{}
	for key, value := range map[string]string{
		"brand": product.Brand, "brand_pronunciation": product.BrandPronunciation,
		"category": product.Category, "short_description": product.ShortDescription,
	} {
		if v := strings.TrimSpace(value); v != "" {
			info[key] = v
		}
	}
	if info["brand"] == "" {
		delete(info, "brand_pronunciation") // a pronunciation means nothing without the brand it replaces
	}
	return info
}

func stableVersion(value any) string {
	data, _ := json.Marshal(value)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func formatOptionalTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func verifyMerchantScope(set map[string]any, tenantID, sessionID string) error {
	scope, ok := set["merchant_scope"].(map[string]any)
	if !ok || strings.TrimSpace(fmt.Sprint(scope["tenant_id"])) != tenantID || strings.TrimSpace(fmt.Sprint(scope["business_session_id"])) != sessionID {
		return fmt.Errorf("%w: script set does not belong to this tenant session", domain.ErrAIRuntimeInvalidTransition)
	}
	return nil
}

func scriptSetProducts(set map[string]any) map[string]struct{} {
	products := map[string]struct{}{}
	if raw, ok := set["product_ids"].([]any); ok {
		for _, value := range raw {
			products[fmt.Sprint(value)] = struct{}{}
		}
	}
	if raw, ok := set["product_ids"].([]string); ok {
		for _, value := range raw {
			products[value] = struct{}{}
		}
	}
	return products
}
