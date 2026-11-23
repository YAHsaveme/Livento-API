package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// Script-first authoring: the owner composes and approves the script while the stream is still draft/scheduled (no
// avatar yet) and the script is bound after the avatar is active. Everything here works from the stream session and
// the per-session script store, never from the runtime row.

// merchantFactsFingerprintKey is the script-store key holding the product facts the script was written from.
const merchantFactsFingerprintKey = "merchant_facts_fingerprint"

// authorableStreamStatuses are the business statuses in which a script may still be created or regenerated.
// Terminal and ending streams never go live again, so spending LLM calls on them is refused.
var authorableStreamStatuses = map[string]bool{
	"draft": true, "scheduled": true, "preparing": true, "ready": true, "live": true, "paused": true,
}

func authorableStreamStatus(status string) bool {
	return authorableStreamStatuses[strings.ToLower(strings.TrimSpace(status))]
}

// MerchantScriptBinder binds the owner's approved script once the avatar is active. It is separate from
// MerchantPreparationManager so fakes of that interface do not have to grow a method.
type MerchantScriptBinder interface {
	BindIfApproved(ctx context.Context, tenantID, sessionID string) error
}

// MerchantPrepareChecker answers the side-effect-free "can this stream be prepared now" question.
type MerchantPrepareChecker interface {
	PrepareCheck(ctx context.Context, tenantID, sessionID string) (*domain.PrepareCheckReport, error)
}

// prepareChecker is the control usecase half of PrepareCheck (provider, balance, cast and avatar connection).
type prepareChecker interface {
	PrepareChecks(ctx context.Context, tenantID, streamSessionID string) (*domain.PrepareCheckReport, error)
}

// requireAuthorable gates the calls that spend LLM budget (Create, StartGeneration, RegeneratePart) on the
// business status read from stream_sessions. It fails closed when the status cannot be read.
func (m *merchantPreparationManager) requireAuthorable(ctx context.Context, tenantID, sessionID string) error {
	reader, ok := m.sessions.(domain.StreamStatusReader)
	if !ok {
		return fmt.Errorf("%w: stream status unavailable", domain.ErrAIRuntimeUnavailable)
	}
	status, err := reader.GetStreamStatus(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	if !authorableStreamStatus(status) {
		return fmt.Errorf("%w: stream is %s, its script can no longer be authored", domain.ErrAIRuntimeInvalidTransition, status)
	}
	return nil
}

// dropPreLiveBinding forgets the binding of the script being replaced while the stream has not gone live yet.
// GoLive re-verifies the binding, so the stream cannot go live on the old text (an old price, after the owner
// refreshed the script to new facts) until the new script is approved and bound. It runs before the new set is
// created so a failed drop changes nothing; if creation then fails the stream stays unbound and the owner binds
// again (the old set, if its facts are unchanged). A live or paused stream keeps its binding: it is what the
// Runtime is speaking, and a re-bind swaps it.
func (m *merchantPreparationManager) dropPreLiveBinding(ctx context.Context, tenantID, sessionID string) error {
	reader, ok := m.sessions.(domain.StreamStatusReader)
	if !ok {
		return fmt.Errorf("%w: stream status unavailable", domain.ErrAIRuntimeUnavailable)
	}
	status, err := reader.GetStreamStatus(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	if s := strings.ToLower(strings.TrimSpace(status)); s != "preparing" && s != "ready" {
		return nil
	}
	session, err := m.runtimeSessionIfAny(ctx, tenantID, sessionID)
	if err != nil || session == nil || session.Metadata[executioncontract.MerchantBindingKey] == nil {
		return err
	}
	if _, err := m.sessions.MergeRuntimeSessionMetadata(ctx, tenantID, sessionID, map[string]any{
		executioncontract.MerchantBindingKey: nil,
	}); err != nil {
		return fmt.Errorf("drop the replaced script binding: %w", err)
	}
	return nil
}

// merchantFactsFingerprint records what the script was written from. "stable" covers the ordered product ids and
// each product's prices, discounts and claims: a change there makes the approved text wrong, so it blocks binding.
// "facts_version" is the whole facts hash (stock, capture times, product info...): a change there only warns.
func merchantFactsFingerprint(order []string, facts map[string]map[string]any, factsVersion string) map[string]any {
	type entry struct {
		ProductID     string `json:"product_id"`
		Prices        any    `json:"prices"`
		Discounts     any    `json:"discounts"`
		AllowedClaims any    `json:"allowed_claims"`
		ClaimsByType  any    `json:"claims_by_type"`
	}
	stable := make([]entry, 0, len(order))
	for _, id := range order {
		fact := facts[id]
		stable = append(stable, entry{id, fact["prices"], fact["discounts"], fact["allowed_claims"], fact["claims_by_type"]})
	}
	return map[string]any{"stable": "sha256:" + stableVersion(stable), "facts_version": factsVersion}
}

type factsDrift int

const (
	factsUnchanged factsDrift = iota
	factsMinorChange
	factsBlockingChange
)

// factsDrift compares today's catalog with the fingerprint stored at Create. A script created before the
// fingerprint existed has none and is never judged.
func (m *merchantPreparationManager) factsDrift(ctx context.Context, tenantID, sessionID string, state map[string]any) (factsDrift, error) {
	stored, ok := state[merchantFactsFingerprintKey].(map[string]any)
	if !ok {
		return factsUnchanged, nil
	}
	products, err := m.products(ctx, tenantID, sessionID)
	if err != nil {
		return factsUnchanged, err
	}
	facts, version, _, _, err := merchantFacts(products, m.opts.Clock())
	if err != nil {
		return factsUnchanged, err
	}
	order := make([]string, 0, len(products))
	for _, product := range products {
		order = append(order, product.ID)
	}
	current := merchantFactsFingerprint(order, facts, version)
	switch {
	case current["stable"] != stored["stable"]:
		return factsBlockingChange, nil
	case current["facts_version"] != stored["facts_version"]:
		return factsMinorChange, nil
	}
	return factsUnchanged, nil
}

func (m *merchantPreparationManager) requireFactsUnchanged(ctx context.Context, tenantID, sessionID string, state map[string]any) error {
	drift, err := m.factsDrift(ctx, tenantID, sessionID, state)
	if err != nil {
		return err
	}
	if drift == factsBlockingChange {
		return fmt.Errorf("%w: product list, prices or claims changed after the script was created", domain.ErrMerchantFactsChanged)
	}
	return nil
}

// unapprovedProducts lists the script set's products whose item is not APPROVED, in script order.
func unapprovedProducts(set map[string]any) []string {
	items, _ := set["items"].(map[string]any)
	var pending []string
	for _, id := range orderedProductIDs(set) {
		item, _ := items[id].(map[string]any)
		if state, _ := item["state"].(string); !strings.EqualFold(state, "approved") {
			pending = append(pending, id)
		}
	}
	return pending
}

// BindIfApproved binds the script after the avatar is active, when the owner already approved every product.
// No script or an incomplete approval is not an error: the stream stays preparing and the owner can still bind by
// hand. A script already bound to the current generation is not bound again, so a redelivered prepare event
// does not call the Runtime twice. Facts drift and Runtime errors are returned for the caller to classify.
func (m *merchantPreparationManager) BindIfApproved(ctx context.Context, tenantID, sessionID string) error {
	defer m.lockGeneration(tenantID, sessionID)() // see Bind
	set, state, err := m.getWithState(ctx, tenantID, sessionID)
	if errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(orderedProductIDs(set)) == 0 || len(unapprovedProducts(set)) > 0 {
		return nil
	}
	bound, err := m.boundToCurrentGeneration(ctx, tenantID, sessionID, set)
	if err != nil || bound {
		return err
	}
	_, err = m.bindSet(ctx, tenantID, sessionID, set, state)
	return err
}

func (m *merchantPreparationManager) boundToCurrentGeneration(ctx context.Context, tenantID, sessionID string, set map[string]any) (bool, error) {
	session, err := m.runtimeSessionIfAny(ctx, tenantID, sessionID)
	if err != nil || session == nil {
		return false, err
	}
	identity, identityErr := executionIdentity(session)
	if identityErr != nil {
		return false, nil // a legacy session records no binding evidence
	}
	binding, _ := session.Metadata[executioncontract.MerchantBindingKey].(map[string]any)
	return binding["script_set_id"] == fmt.Sprint(set["id"]) &&
		binding["generation"] == identity.Generation &&
		binding["runtime_session_id"] == identity.RuntimeSessionID, nil
}

// PrepareCheck is the control usecase's checks plus, for a merchant-preparation stream, whether the script is
// approved and still matches the catalog. It reads only; nothing is started, written or charged.
func (m *merchantPreparationManager) PrepareCheck(ctx context.Context, tenantID, sessionID string) (*domain.PrepareCheckReport, error) {
	if err := m.ready(); err != nil {
		return nil, err
	}
	checker, ok := m.control.(prepareChecker)
	if !ok {
		return nil, fmt.Errorf("%w: prepare check unavailable", domain.ErrAIRuntimeUnavailable)
	}
	report, err := checker.PrepareChecks(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if report.ScriptRequired {
		report.Checks = append(report.Checks, m.scriptChecks(ctx, tenantID, sessionID)...)
	}
	report.OK = allChecksPass(report.Checks)
	return report, nil
}

func allChecksPass(checks []domain.PrepareCheck) bool {
	for _, check := range checks {
		if !check.OK {
			return false
		}
	}
	return true
}

func (m *merchantPreparationManager) scriptChecks(ctx context.Context, tenantID, sessionID string) []domain.PrepareCheck {
	set, state, err := m.getWithState(ctx, tenantID, sessionID)
	if errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		return []domain.PrepareCheck{{ID: "script_approved", Code: "script_missing", Message: "Bạn chưa soạn kịch bản cho phiên này."}}
	}
	if err != nil {
		return []domain.PrepareCheck{prepareFailure(ctx, "script_approved", err)}
	}
	approved := domain.PrepareCheck{ID: "script_approved", OK: true}
	if pending := unapprovedProducts(set); len(pending) > 0 || len(orderedProductIDs(set)) == 0 {
		approved = domain.PrepareCheck{ID: "script_approved", Code: "script_not_approved",
			Message: fmt.Sprintf("Còn %d sản phẩm chưa được duyệt kịch bản.", len(pending))}
	}
	return []domain.PrepareCheck{approved, m.factsCheck(ctx, tenantID, sessionID, state)}
}

func (m *merchantPreparationManager) factsCheck(ctx context.Context, tenantID, sessionID string, state map[string]any) domain.PrepareCheck {
	drift, err := m.factsDrift(ctx, tenantID, sessionID, state)
	switch {
	case err != nil:
		return prepareFailure(ctx, "merchant_facts", err)
	case drift == factsBlockingChange:
		return domain.PrepareCheck{ID: "merchant_facts", Code: "merchant_facts_changed",
			Message: "Danh sách sản phẩm, giá hoặc thông tin sản phẩm đã đổi sau khi soạn kịch bản. Hãy soạn lại kịch bản."}
	case drift == factsMinorChange:
		return domain.PrepareCheck{ID: "merchant_facts", OK: true, Code: "merchant_facts_updated",
			Message: "Một số thông tin phụ (ví dụ tồn kho) đã đổi; kịch bản vẫn dùng được."}
	}
	return domain.PrepareCheck{ID: "merchant_facts", OK: true}
}
