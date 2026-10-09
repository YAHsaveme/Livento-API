package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// merchantGenerationKey is a separate top-level session metadata key:
// MergeRuntimeSessionMetadata replaces top-level keys, so storing it inside
// "merchant_preparation" would be clobbered by Create (and vice versa).
const merchantGenerationKey = "merchant_generation"

// StartGeneration starts (or returns the running) Runtime generate-batch for
// this session's own script set. Ids never come from the client.
func (m *merchantPreparationManager) StartGeneration(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	setID := fmt.Sprint(set["id"])
	order := orderedProductIDs(set)
	if len(order) == 0 {
		return nil, fmt.Errorf("%w: preparation has no products", domain.ErrValidation)
	}
	prev := m.storedBatchID(ctx, tenantID, sessionID, setID)
	if prev != "" {
		snap, err := m.authoring.GetMerchantGeneration(ctx, setID, prev)
		if err != nil {
			return nil, err
		}
		if generationStatus(snap) == "running" {
			return map[string]any{"status": "running", "total": len(order), "batch_id": prev}, nil
		}
	}
	// Same key for every concurrent click that saw the same previous batch, so
	// Runtime dedups them to one batch; a finished batch yields a fresh key.
	sum := sha256.Sum256([]byte(setID + "|" + prev))
	started, err := m.authoring.StartMerchantGeneration(ctx, setID, map[string]any{
		"product_ids":       order,
		"target_duration_s": m.opts.GenerationTargetSeconds,
		"ordered_units":     true,
		"idempotency_key":   "mg-" + hex.EncodeToString(sum[:])[:40],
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
	if m.sessions == nil {
		return nil, fmt.Errorf("%w: runtime session metadata unavailable", domain.ErrAIRuntimeUnavailable)
	}
	if _, err := m.sessions.MergeRuntimeSessionMetadata(ctx, tenantID, sessionID, map[string]any{
		merchantGenerationKey: map[string]any{"script_set_id": setID, "batch_id": batchID},
	}); err != nil {
		return nil, fmt.Errorf("persist merchant generation: %w", err)
	}
	return map[string]any{"status": "running", "total": len(order), "batch_id": batchID}, nil
}

// GetGeneration reports status and per-product progress in owner order.
func (m *merchantPreparationManager) GetGeneration(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	setID := fmt.Sprint(set["id"])
	batchID := m.storedBatchID(ctx, tenantID, sessionID, setID)
	status := "idle"
	var snap map[string]any
	if batchID != "" {
		if snap, err = m.authoring.GetMerchantGeneration(ctx, setID, batchID); err != nil {
			return nil, err
		}
		status = generationStatus(snap)
	}
	return generationView(set, snap, status), nil
}

// CancelGeneration cancels only this session's own running batch.
func (m *merchantPreparationManager) CancelGeneration(ctx context.Context, tenantID, sessionID string) (map[string]any, error) {
	set, err := m.Get(ctx, tenantID, sessionID)
	if err != nil {
		return nil, err
	}
	setID := fmt.Sprint(set["id"])
	batchID := m.storedBatchID(ctx, tenantID, sessionID, setID)
	if batchID == "" {
		return nil, fmt.Errorf("%w: no generation to cancel", domain.ErrAIRuntimeInvalidTransition)
	}
	snap, err := m.authoring.GetMerchantGeneration(ctx, setID, batchID)
	if err != nil {
		return nil, err
	}
	if generationStatus(snap) == "running" {
		if _, err := m.authoring.CancelMerchantGeneration(ctx, setID, batchID); err != nil {
			return nil, err
		}
	}
	return m.GetGeneration(ctx, tenantID, sessionID)
}

func (m *merchantPreparationManager) storedBatchID(ctx context.Context, tenantID, sessionID, setID string) string {
	if m.sessions == nil {
		return ""
	}
	session, err := m.sessions.GetRuntimeSession(ctx, tenantID, sessionID)
	if err != nil || session == nil {
		return ""
	}
	rec, _ := session.Metadata[merchantGenerationKey].(map[string]any)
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

func generationView(set, snap map[string]any, status string) map[string]any {
	order := orderedProductIDs(set)
	perProduct := map[string]string{}
	if raw, ok := snap["products"].([]any); ok {
		for _, v := range raw {
			p, _ := v.(map[string]any)
			id, _ := p["product_id"].(string)
			st, _ := p["status"].(string)
			perProduct[id] = st
		}
	}
	products := make([]map[string]any, 0, len(order))
	done := 0
	for _, id := range order {
		state, msg := "pending", "Đang chờ"
		switch perProduct[id] {
		case "done":
			state, msg = "done", "Đã soạn xong"
			done++
		case "running":
			state, msg = "running", "Đang soạn kịch bản"
		case "failed":
			state, msg = "failed", "Chưa soạn được một số phần, bạn sửa tay các phần có dấu < >"
		}
		products = append(products, map[string]any{"product_id": id, "state": state, "message": msg})
	}
	return map[string]any{"status": status, "total": len(order), "done": done, "products": products}
}
