package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/authoringpolicy"
	"github.com/livento/livento/pkg/executioncontract"
)

// merchantGenerationKey is a separate top-level script preparation key:
// MergeScriptPreparation replaces top-level keys, so storing it inside
// "merchant_preparation" would be clobbered by Create (and vice versa).
const merchantGenerationKey = "merchant_generation"

func generationBudgetUsed(meta map[string]any) int {
	rec, _ := meta["merchant_generation_budget"].(map[string]any)
	switch used := rec["used"].(type) {
	case int:
		return used
	case float64:
		return int(used)
	default:
		return 0
	}
}

func reservedTarget(meta map[string]any) int {
	rec, _ := meta["merchant_generation_budget"].(map[string]any)
	target := 0
	switch value := rec["target_seconds"].(type) {
	case int:
		target = value
	case float64:
		target = int(value)
	}
	if target < 60 || target > 1200 {
		return 0
	}
	return target
}

func (m *merchantPreparationManager) authoringPolicy(ctx context.Context) (authoringpolicy.Policy, error) {
	if m.opts.Policy != nil {
		p, err := m.opts.Policy.AuthoringPolicy(ctx)
		if err != nil {
			return p, fmt.Errorf("%w: authoring policy unavailable", domain.ErrAIRuntimeUnavailable)
		}
		return p, nil
	}
	p := authoringpolicy.Default()
	p.TargetSeconds, p.FullRuns = m.opts.GenerationTargetSeconds, m.opts.GenerationMaxRuns
	return p, nil
}

func (m *merchantPreparationManager) generationBudgetView(view, meta map[string]any, policy authoringpolicy.Policy) map[string]any {
	remaining := policy.FullRuns - generationBudgetUsed(meta)
	if remaining < 0 {
		remaining = 0
	}
	view["remaining_generations"] = remaining
	view["generation_limit"] = policy.FullRuns
	view["target_duration_s"] = policy.TargetSeconds
	if view["status"] == "running" && reservedTarget(meta) > 0 {
		view["target_duration_s"] = reservedTarget(meta)
	}
	rec, _ := meta["merchant_part_generation_budget"].(map[string]any)
	used := 0
	switch value := rec["used"].(type) {
	case int:
		used = value
	case float64:
		used = int(value)
	}
	remainingParts := policy.PartRuns - used
	if remainingParts < 0 {
		remainingParts = 0
	}
	view["remaining_part_generations"] = remainingParts
	view["part_generation_limit"] = policy.PartRuns
	return view
}

// StartGeneration starts (or returns the running) Runtime generate-batch for
// this session's own script set. Ids never come from the client.
func (m *merchantPreparationManager) StartGeneration(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	if err := m.ready(); err != nil {
		return nil, err
	}
	defer m.lockGeneration(tenantID, sessionID)()
	if err := m.requireAuthorable(ctx, tenantID, sessionID); err != nil {
		return nil, err
	}
	products, err := m.products(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if len(products) == 0 {
		return nil, domain.ErrNoSellableProducts
	}
	policy, err := m.authoringPolicy(ctx)
	if err != nil {
		return nil, err
	}
	set, _, err := m.getWithState(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	setID, err := scriptSetID(set)
	if err != nil {
		return nil, err
	}
	order := orderedProductIDs(set)
	if len(order) == 0 {
		return nil, domain.ErrNoSellableProducts
	}
	meta, err := m.scriptMeta(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	prev := storedBatchID(meta, setID)
	if prev != "" {
		snap, err := m.priorBatch(ctx, setID, prev)
		if err != nil {
			return nil, err
		}
		if generationStatus(snap) == "running" {
			view := generationView(set, snap, "running", generationBatchScope(meta))
			view["batch_id"] = prev
			return m.generationBudgetView(view, meta, policy), nil
		}
	}
	if scriptSetLocked(set, meta, setID) {
		return nil, fmt.Errorf("%w: script set is already approved or bound; generating again would replace approved text", domain.ErrAIRuntimeInvalidTransition)
	}
	// Same key for every click that resolved the same previous batch, so
	// Runtime dedups them to one batch; a finished batch yields a fresh key.
	sum := sha256.Sum256([]byte(setID + "|" + prev))
	requestKey := "mg-" + hex.EncodeToString(sum[:])[:40]
	budget, ok := m.sessions.(domain.MerchantGenerationBudget)
	if !ok {
		return nil, fmt.Errorf("%w: durable generation budget unavailable", domain.ErrAIRuntimeUnavailable)
	}
	productIDs, replace := generationScope(set, order)
	reserved, err := budget.ReserveMerchantGeneration(ctx, tenantID, sessionID, setID, prev, requestKey, policy.FullRuns, policy.TargetSeconds, productIDs, replace)
	if err != nil {
		return nil, err
	}
	if !reserved {
		return nil, domain.ErrMerchantGenerationLimit
	}
	reservedMeta, err := m.scriptMeta(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	reservation, _ := reservedMeta["merchant_generation_budget"].(map[string]any)
	target := reservedTarget(reservedMeta)
	if reservation["request_key"] != requestKey || target == 0 {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	// An ambiguous Runtime response can leave new script text behind. Retry the same request with
	// the original scope. Reservations made before scope was stored always sent the full order.
	productIDs, replace = order, true
	if pinned := orderedProductIDs(reservation); len(pinned) > 0 {
		productIDs = pinned
		replace, _ = reservation["replace_existing"].(bool)
	}
	started, err := m.authoring.StartMerchantGeneration(ctx, setID, map[string]any{
		"product_ids":       productIDs,
		"target_duration_s": target,
		"ordered_units":     true,
		"replace_existing":  replace,
		"idempotency_key":   requestKey,
	})
	if err != nil {
		return nil, err
	}
	batchID := ""
	if id, ok := started["batch_id"].(string); ok {
		batchID = strings.TrimSpace(id)
	}
	if batchID == "" {
		return nil, fmt.Errorf("%w: runtime returned no generation batch", domain.ErrAIRuntimeUnavailable)
	}
	// Compare-and-set on the stored values (safe across replicas): writes only if
	// the preparation is still this set and the generation record is still prev.
	merger, ok := m.sessions.(domain.AIRuntimeSessionGenerationMerger)
	if !ok {
		return nil, fmt.Errorf("%w: conditional session metadata update unavailable", domain.ErrAIRuntimeUnavailable)
	}
	written, err := merger.MergeMerchantGenerationIf(ctx, tenantID, sessionID, setID, prev, batchID)
	if err != nil {
		return nil, fmt.Errorf("persist merchant generation: %w", err)
	}
	if !written {
		return nil, fmt.Errorf("%w: preparation or generation changed concurrently", domain.ErrAIRuntimeInvalidTransition)
	}
	view := generationView(set, nil, "running", productIDs)
	view["batch_id"] = batchID
	currentMeta, err := m.scriptMeta(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	return m.generationBudgetView(view, currentMeta, policy), nil
}

// lockGeneration serializes start/cancel/create per (tenant, session) inside this
// process and returns the unlock func. The entry is removed when nobody holds or
// waits for it, so the map does not grow. Cross-replica safety comes from the
// conditional metadata update (MergeMerchantGenerationIf), not from this lock.
func (m *merchantPreparationManager) lockGeneration(tenantID, sessionID string) func() {
	key := tenantID + "/" + sessionID
	m.genMu.Lock()
	if m.genLocks == nil {
		m.genLocks = map[string]*generationLock{}
	}
	l := m.genLocks[key]
	if l == nil {
		l = &generationLock{}
		m.genLocks[key] = l
	}
	l.refs++
	m.genMu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		m.genMu.Lock()
		if l.refs--; l.refs == 0 {
			delete(m.genLocks, key)
		}
		m.genMu.Unlock()
	}
}

type generationLock struct {
	mu   sync.Mutex
	refs int // guarded by merchantPreparationManager.genMu
}

// GetGeneration reports status and per-product progress in owner order.
func (m *merchantPreparationManager) GetGeneration(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	setID, err := scriptSetID(set)
	if err != nil {
		return nil, err
	}
	meta, err := m.scriptMeta(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	batchID := storedBatchID(meta, setID)
	status := "idle"
	var snap map[string]any
	if batchID != "" {
		if snap, err = m.priorBatch(ctx, setID, batchID); err != nil {
			return nil, err
		}
		status = generationStatus(snap)
	}
	policy, err := m.authoringPolicy(ctx)
	if err != nil {
		return nil, err
	}
	var scope []string
	if snap != nil {
		scope = generationBatchScope(meta)
	}
	return m.generationBudgetView(generationView(set, snap, status, scope), meta, policy), nil
}

// CancelGeneration cancels only this session's own running batch.
func (m *merchantPreparationManager) CancelGeneration(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	unlock := m.lockGeneration(tenantID, sessionID)
	err := m.cancelLocked(ctx, tenantID, sessionID)
	unlock()
	if err != nil {
		return nil, err
	}
	return m.GetGeneration(ctx, tenantID, sessionID)
}

func (m *merchantPreparationManager) cancelLocked(ctx context.Context, tenantID, sessionID string) error {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	setID, err := scriptSetID(set)
	if err != nil {
		return err
	}
	meta, err := m.scriptMeta(ctx, tenantID, sessionID)
	if err != nil {
		return err
	}
	batchID := storedBatchID(meta, setID)
	if batchID == "" {
		return fmt.Errorf("%w: no generation to cancel", domain.ErrAIRuntimeInvalidTransition)
	}
	snap, err := m.priorBatch(ctx, setID, batchID)
	if err != nil {
		return err
	}
	if generationStatus(snap) == "running" {
		if _, err := m.authoring.CancelMerchantGeneration(ctx, setID, batchID); err != nil {
			return err
		}
	}
	return nil
}

func scriptSetID(set map[string]any) (string, error) {
	id, _ := set["id"].(string)
	if strings.TrimSpace(id) == "" {
		return "", fmt.Errorf("%w: script set id is missing", domain.ErrValidation)
	}
	return id, nil
}

// priorBatch reads the stored batch; a Runtime 404 (batch gone) is treated as
// no batch (nil snapshot = idle). Other errors surface.
func (m *merchantPreparationManager) priorBatch(ctx context.Context, setID, batchID string) (map[string]any, error) {
	snap, err := m.authoring.GetMerchantGeneration(ctx, setID, batchID)
	var httpErr *AIRuntimeHTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	return snap, err
}

// runtimeSessionIfAny returns the runtime row, or nil before the avatar has been connected: script authoring happens
// at draft, so the row is optional. Only a genuinely absent row is nil; read errors propagate.
func (m *merchantPreparationManager) runtimeSessionIfAny(ctx context.Context, tenantID, sessionID string) (*domain.AIRuntimeSession, error) {
	if m.sessions == nil {
		return nil, fmt.Errorf("%w: runtime session metadata unavailable", domain.ErrAIRuntimeUnavailable)
	}
	session, err := m.sessions.GetRuntimeSession(ctx, tenantID, sessionID)
	if errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		return nil, nil
	}
	return session, err
}

func (m *merchantPreparationManager) scriptStore() (domain.ScriptPreparationStore, error) {
	store, ok := m.sessions.(domain.ScriptPreparationStore)
	if !ok {
		return nil, fmt.Errorf("%w: script preparation store unavailable", domain.ErrAIRuntimeUnavailable)
	}
	return store, nil
}

// scriptState reads the stored script pointers. A session that predates the
// store is adopted from its runtime metadata first, so budgets already spent
// there are never reset; found is false when neither place has them.
func (m *merchantPreparationManager) scriptState(ctx context.Context, tenantID, sessionID string) (map[string]any, bool, error) {
	store, err := m.scriptStore()
	if err != nil {
		return nil, false, err
	}
	state, found, err := store.GetScriptPreparation(ctx, tenantID, sessionID)
	if err != nil || found {
		return state, found, err
	}
	if _, err := store.AdoptLegacyScriptPreparation(ctx, tenantID, sessionID); err != nil {
		return nil, false, err
	}
	return store.GetScriptPreparation(ctx, tenantID, sessionID)
}

// scriptMeta is what the generation logic reads: the script keys from the
// store plus the approved binding, which stays on the runtime row (absent while
// there is no row: nothing is bound yet). Read errors propagate (only a
// genuinely absent record means "no batch" / "not bound").
func (m *merchantPreparationManager) scriptMeta(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	session, err := m.runtimeSessionIfAny(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	state, _, err := m.scriptState(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	meta := make(map[string]any, len(state)+1)
	for key, value := range state {
		meta[key] = value
	}
	if session != nil {
		if binding, ok := session.Metadata[executioncontract.MerchantBindingKey]; ok {
			meta[executioncontract.MerchantBindingKey] = binding
		}
	}
	return meta, nil
}

// scriptSetLocked reports an approved item (wire state APPROVED) or a recorded
// approved binding of this set; generation must not replace approved text.
func scriptSetLocked(set, meta map[string]any, setID string) bool {
	items, _ := set["items"].(map[string]any)
	for _, raw := range items {
		if item, _ := raw.(map[string]any); item != nil {
			if st, _ := item["state"].(string); strings.EqualFold(st, "approved") {
				return true
			}
		}
	}
	binding, _ := meta[executioncontract.MerchantBindingKey].(map[string]any)
	bound, _ := binding["script_set_id"].(string)
	return bound == setID
}

// generationScope picks what a full generation writes. When some products already have script text and others have none
// (a product added to the session later, or one the owner never generated), only the empty products are written and the
// existing text is kept (replace_existing false). Otherwise (all empty, or all written) every product is (re)written, as before.
func generationScope(set map[string]any, order []string) ([]string, bool) {
	empty := []string{}
	for _, id := range order {
		if !productHasScriptText(set, id) {
			empty = append(empty, id)
		}
	}
	if len(empty) > 0 && len(empty) < len(order) {
		return empty, false
	}
	return order, true
}

// productHasScriptText looks at both the version and its individual parts.
func productHasScriptText(set map[string]any, productID string) bool {
	items, _ := set["items"].(map[string]any)
	item, _ := items[productID].(map[string]any)
	version, _ := item["current_version"].(map[string]any)
	if version == nil {
		id, _ := item["current_version_id"].(string)
		return id != "" // legacy Runtime response omits the body of an existing version
	}
	for _, key := range []string{"display_text", "spoken_text"} {
		if text, _ := version[key].(string); strings.TrimSpace(text) != "" {
			return true
		}
	}
	parts, _ := version["parts"].([]any)
	for _, raw := range parts {
		part, _ := raw.(map[string]any)
		for _, key := range []string{"display_text", "spoken_text"} {
			if text, _ := part[key].(string); strings.TrimSpace(text) != "" {
				return true
			}
		}
	}
	return false
}

// Read from the batch record because the budget may already hold a reservation for the next batch.
func generationBatchScope(meta map[string]any) []string {
	record, _ := meta[merchantGenerationKey].(map[string]any)
	return orderedProductIDs(record)
}

func storedBatchID(meta map[string]any, setID string) string {
	rec, _ := meta[merchantGenerationKey].(map[string]any)
	if s, _ := rec["script_set_id"].(string); s != setID {
		return "" // record belongs to a previous script set
	}
	id, _ := rec["batch_id"].(string)
	return strings.TrimSpace(id)
}

func orderedProductIDs(set map[string]any) []string {
	out := []string{}
	switch raw := set["product_ids"].(type) {
	case []any:
		for _, v := range raw {
			out = append(out, fmt.Sprint(v))
		}
	case []string:
		out = append(out, raw...)
	}
	return out
}

// generationStatus maps Runtime batch outcome (not the optimistic batch
// status) to idle|running|succeeded|partial|failed.
func generationStatus(snap map[string]any) string {
	outcome, _ := snap["outcome"].(string)
	switch outcome {
	case "running", "succeeded", "partial", "failed":
		return outcome
	default: // cancelled or unknown: nothing in flight, owner may start again
		return "idle"
	}
}

// generationView: done counts finished products (done + failed), like Runtime.
func generationView(set, snap map[string]any, status string, scope []string) map[string]any {
	order := orderedProductIDs(set)
	perProduct := map[string]string{}
	details := map[string]map[string]any{}
	if raw, ok := snap["products"].([]any); ok {
		for _, v := range raw {
			p, _ := v.(map[string]any)
			id, _ := p["product_id"].(string)
			st, _ := p["status"].(string)
			perProduct[id] = st
			details[id] = p
		}
	}
	products := make([]map[string]any, 0, len(order))
	done, total, knownAll := 0, 0, true
	for _, id := range order {
		state, msg := "pending", "Đang chờ"
		switch perProduct[id] {
		case "":
			if len(scope) > 0 && !slices.Contains(scope, id) {
				state, msg = "done", "Đã có kịch bản"
				done++
			}
		case "done":
			state, msg = "done", "Đã soạn xong"
			done++
		case "running":
			state, msg = "running", "Đang soạn kịch bản"
		case "cancelled":
			msg = "Đã dừng"
		case "failed":
			state, msg = "failed", "Một số phần chưa đáp ứng kiểm tra thông tin hoặc độ dài. Các phần đã tạo được giữ để bạn soạn lại riêng phần cần sửa."
			done++
		}
		entry := map[string]any{"product_id": id, "state": state, "message": msg}
		if details[id]["kept_previous_version"] == true {
			entry["message"] = "Bản mới chưa đạt kiểm tra, hệ thống đã giữ nguyên kịch bản trước đó. Bạn có thể soạn lại riêng phần cần cải thiện."
		}
		if fallback, ok := details[id]["fallback_units"].([]any); ok && len(fallback) > 0 {
			entry["recovered_parts"] = len(fallback)
			entry["message"] = fmt.Sprintf("%d phần dùng thông tin gốc vì bản AI chưa đạt kiểm tra. Kịch bản vẫn được giữ; bạn có thể soạn lại riêng phần muốn diễn đạt tự nhiên hơn.", len(fallback))
		}
		if attn, ids, idx, known := selectedAttention(set, id); known {
			entry["needs_attention_count"] = attn
			entry["needs_attention_part_ids"] = ids
			entry["needs_attention_segment_indexes"] = idx
			total += attn
		} else {
			knownAll = false
		}
		if issues, ok := details[id]["issues"].([]any); ok && len(issues) > 0 {
			issue, _ := issues[0].(map[string]any)
			code, _ := issue["rule_id"].(string)
			switch code {
			case "CLAIM_PRICE", "CLAIM_DISCOUNT", "CLAIM_FACTUAL":
				entry["message"] = "Lời soạn có thông tin chưa khớp dữ liệu sản phẩm đã duyệt. Soạn lại riêng phần có lỗi; các phần khác vẫn được giữ."
			case "SPEECH_DURATION_TOTAL", "SPEECH_DURATION_SEGMENT":
				entry["message"] = "Độ dài lời soạn chưa đáp ứng kiểm tra. Bạn có thể soạn lại riêng phần có lỗi."
			case "REPETITION_LOCAL", "REPETITION_CROSS":
				entry["message"] = "Lời soạn lặp cách diễn đạt quá nhiều. Bạn có thể soạn lại riêng phần bị lặp."
			}
		}
		products = append(products, entry)
	}
	view := map[string]any{"status": status, "total": len(order), "done": done, "products": products}
	if knownAll && len(order) > 0 { // never report a fabricated 0 when any product is unknown
		view["needs_attention_count"] = total
	}
	return view
}

// selectedAttention counts parts of the SELECTED version that need review
// (each part once), never from batch history. known=false for legacy Runtime
// responses without a current_version, so old payloads gain no misleading 0.
func selectedAttention(set map[string]any, productID string) (count int, partIDs []string, indexes []int, known bool) {
	partIDs, indexes = []string{}, []int{}
	items, _ := set["items"].(map[string]any)
	item, _ := items[productID].(map[string]any)
	version, _ := item["current_version"].(map[string]any)
	if version == nil {
		return 0, partIDs, indexes, false
	}
	parts, hasParts := version["parts"].([]any)
	if !hasParts {
		n, ok := version["needs_attention_count"].(float64)
		return int(n), partIDs, indexes, ok
	}
	seen := map[string]bool{}
	for i, raw := range parts {
		part, _ := raw.(map[string]any)
		if part["needs_regeneration"] != true {
			continue
		}
		if id, _ := part["part_id"].(string); id != "" {
			if seen[id] {
				continue
			}
			seen[id] = true
			partIDs = append(partIDs, id)
		}
		switch n := part["segment_index"].(type) {
		case float64:
			indexes = append(indexes, int(n))
		case int:
			indexes = append(indexes, n)
		default:
			indexes = append(indexes, i)
		}
		count++
	}
	return count, partIDs, indexes, true
}
