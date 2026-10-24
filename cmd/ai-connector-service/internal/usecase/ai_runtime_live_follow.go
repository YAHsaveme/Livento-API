package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// ErrLiveFollowSessionMismatch means the Runtime answered for another tenant, business session, runtime session or
// generation than the one the caller asked about. The snapshot is never returned in that case.
var ErrLiveFollowSessionMismatch = errors.New("live_follow_session_mismatch")

// liveFollowReadTimeout keeps the Studio poll short; the Runtime snapshot is an in-memory read.
const liveFollowReadTimeout = 4 * time.Second

// RuntimeLiveFollowClient is optional: a provider without it reports live follow as disabled.
type RuntimeLiveFollowClient interface {
	GetLiveFollow(ctx context.Context, runtimeSessionID string) (json.RawMessage, error)
}

// liveFollowDisabled is what Studio gets when there is nothing to follow (flag off, not attached, no P0 contract).
// reason is a fixed code, never upstream text.
func liveFollowDisabled(reason string) json.RawMessage {
	out, _ := json.Marshal(map[string]any{"schema_version": 1, "enabled": false, "reason": reason})
	return out
}

// GetLiveFollow returns the Runtime live-follow snapshot for a business session, unchanged, after checking that it
// belongs to exactly this tenant/session/generation. It adds nothing and keeps no state (no table, schema stays).
func (u *aiRuntimeControlUsecase) GetLiveFollow(ctx context.Context, tenantID, streamSessionID string) (json.RawMessage, error) {
	session, err := u.GetSession(ctx, tenantID, streamSessionID)
	if err != nil {
		if errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
			return liveFollowDisabled("not_attached"), nil
		}
		return nil, err
	}
	identity, err := executionIdentity(session)
	if err != nil {
		return liveFollowDisabled("no_execution_contract"), nil
	}
	client, ok := u.runtime().(RuntimeLiveFollowClient)
	if !ok {
		return liveFollowDisabled("unsupported"), nil
	}
	readCtx, cancel := context.WithTimeout(ctx, liveFollowReadTimeout)
	defer cancel()
	raw, err := client.GetLiveFollow(readCtx, identity.RuntimeSessionID)
	if err != nil {
		var httpErr *AIRuntimeHTTPError
		if errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
			return liveFollowDisabled("not_attached"), nil
		}
		return nil, err
	}
	var head struct {
		SchemaVersion     int    `json:"schema_version"`
		Enabled           bool   `json:"enabled"`
		TenantID          string `json:"tenant_id"`
		BusinessSessionID string `json:"business_session_id"`
		RuntimeSessionID  string `json:"runtime_session_id"`
		Generation        string `json:"generation"`
	}
	if err := json.Unmarshal(raw, &head); err != nil || head.SchemaVersion == 0 {
		return nil, fmt.Errorf("%w: live follow snapshot is not valid", domain.ErrAIRuntimeUnavailable)
	}
	if !head.Enabled {
		return liveFollowDisabled("runtime_disabled"), nil
	}
	if head.TenantID != identity.TenantID || head.BusinessSessionID != identity.BusinessSessionID ||
		head.RuntimeSessionID != identity.RuntimeSessionID || head.Generation != identity.Generation {
		return nil, ErrLiveFollowSessionMismatch
	}
	return raw, nil
}
