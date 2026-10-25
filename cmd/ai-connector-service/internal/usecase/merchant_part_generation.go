package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type MerchantPartRequest struct {
	ProductID      string `json:"product_id"`
	SegmentIndex   int    `json:"segment_index"`
	VersionID      string `json:"version_id"`
	IdempotencyKey string `json:"idempotency_key"`
	// Stable part identity (preferred by Runtime over the index) and the
	// owner's explicit choice for a legacy part whose brief was never stored.
	PartID string `json:"part_id,omitempty"`
	Intent string `json:"intent,omitempty"`
}
type MerchantPartPreparationManager interface {
	RegeneratePart(context.Context, string, string, MerchantPartRequest) (map[string]any, error)
	GetPartWorkflow(context.Context, string, string, string, string) (map[string]any, error)
}
type MerchantAuthoringPolicyManager interface {
	GetAuthoringPolicy(context.Context, string, string) (map[string]any, error)
}

func (m *merchantPreparationManager) GetAuthoringPolicy(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	meta, err := m.sessionMetadata(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	policy, err := m.authoringPolicy(ctx)
	if err != nil {
		return nil, err
	}
	return m.generationBudgetView(map[string]any{"status": "idle", "total": 0, "done": 0, "products": []any{}}, meta, policy), nil
}

type merchantPartAuthoringClient interface {
	RegenerateMerchantPart(context.Context, string, string, int, map[string]any) (map[string]any, error)
	GetMerchantPartWorkflow(context.Context, string, string, string) (map[string]any, error)
}
type merchantPartBudget interface {
	ReserveMerchantPartGeneration(context.Context, string, string, string, string, int) (bool, error)
}

func (m *merchantPreparationManager) RegeneratePart(ctx context.Context, tenantID, sessionID string, req MerchantPartRequest) (map[string]any, error) {
	defer m.lockGeneration(tenantID, sessionID)()
	if req.ProductID == "" || req.VersionID == "" || len(req.IdempotencyKey) < 1 || len(req.IdempotencyKey) > 128 || req.SegmentIndex < 0 || req.SegmentIndex > 300 {
		return nil, fmt.Errorf("%w: invalid part request", domain.ErrValidation)
	}
	if req.Intent != "" && req.Intent != "recap" && req.Intent != "intro" {
		return nil, fmt.Errorf("%w: intent must be recap or intro", domain.ErrValidation)
	}
	if req.PartID != "" && !validRuntimeID(req.PartID) {
		return nil, fmt.Errorf("%w: invalid part_id", domain.ErrValidation)
	}
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	setID, err := scriptSetID(set)
	if err != nil {
		return nil, err
	}
	if _, ok := scriptSetProducts(set)[req.ProductID]; !ok {
		return nil, domain.ErrValidation
	}
	meta, err := m.sessionMetadata(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	client, ok := m.authoring.(merchantPartAuthoringClient)
	if !ok {
		return nil, domain.ErrAIRuntimeUnavailable
	}
	sum := sha256.Sum256([]byte(setID + "|" + req.ProductID + "|" + req.VersionID + "|" + fmt.Sprint(req.SegmentIndex) + "|" + req.IdempotencyKey))
	key := "mp-" + hex.EncodeToString(sum[:])
	// part_id/intent are not in the key hash: the same click key with another
	// intent must reach Runtime, which answers idempotency_conflict (409).
	body := map[string]any{"idempotency_key": key, "expected_version_id": req.VersionID}
	if req.PartID != "" {
		body["part_id"] = req.PartID
	}
	if req.Intent != "" {
		body["intent"] = req.Intent
	}
	record, _ := meta["merchant_part_generation_budget"].(map[string]any)
	known := false
	switch keys := record["keys"].(type) {
	case map[string]any:
		known = keys[key] == true
	case map[string]bool:
		known = keys[key]
	}
	// A reserved, source-scoped replay may read the original workflow even
	// after it committed. Runtime validates its original source/index; an
	// unknown stale operation still fails before any provider dispatch.
	if known {
		return client.RegenerateMerchantPart(ctx, setID, req.ProductID, req.SegmentIndex, body)
	}
	items, _ := set["items"].(map[string]any)
	item, _ := items[req.ProductID].(map[string]any)
	if item["current_version_id"] != req.VersionID || item["state"] == "APPROVED" {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	version, _ := item["current_version"].(map[string]any)
	parts, _ := version["parts"].([]any)
	found := false
	for _, value := range parts {
		part, _ := value.(map[string]any)
		switch index := part["segment_index"].(type) {
		case float64:
			found = found || index == float64(req.SegmentIndex)
		case int:
			found = found || index == req.SegmentIndex
		}
	}
	if !found {
		return nil, fmt.Errorf("%w: selected AI part is unavailable", domain.ErrValidation)
	}
	binding, _ := meta[executioncontract.MerchantBindingKey].(map[string]any)
	if binding["script_set_id"] == setID {
		return nil, domain.ErrAIRuntimeInvalidTransition
	}
	if batchID := storedBatchID(meta, setID); batchID != "" {
		snapshot, err := m.priorBatch(ctx, setID, batchID)
		if err != nil {
			return nil, err
		}
		if generationStatus(snapshot) == "running" {
			return nil, domain.ErrAIRuntimeInvalidTransition
		}
	}
	policy, err := m.authoringPolicy(ctx)
	if err != nil {
		return nil, err
	}
	budget, ok := m.sessions.(merchantPartBudget)
	if !ok {
		return nil, domain.ErrAIRuntimeUnavailable
	}
	reserved, err := budget.ReserveMerchantPartGeneration(ctx, tenantID, sessionID, setID, key, policy.PartRuns)
	if err != nil {
		return nil, err
	}
	if !reserved {
		current, err := m.sessionMetadata(ctx, tenantID, sessionID)
		if err != nil {
			return nil, err
		}
		prep, _ := current["merchant_preparation"].(map[string]any)
		if prep["script_set_id"] != setID {
			return nil, domain.ErrAIRuntimeInvalidTransition
		}
		return nil, domain.ErrMerchantPartGenerationLimit
	}
	return client.RegenerateMerchantPart(ctx, setID, req.ProductID, req.SegmentIndex, body)
}

func (m *merchantPreparationManager) GetPartWorkflow(ctx context.Context, tenantID, sessionID, productID, workflowID string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	if _, ok := scriptSetProducts(set)[productID]; !ok {
		return nil, domain.ErrValidation
	}
	setID, err := scriptSetID(set)
	if err != nil {
		return nil, err
	}
	client, ok := m.authoring.(merchantPartAuthoringClient)
	if !ok {
		return nil, domain.ErrAIRuntimeUnavailable
	}
	return client.GetMerchantPartWorkflow(ctx, setID, productID, workflowID)
}
