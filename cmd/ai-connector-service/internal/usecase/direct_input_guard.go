package usecase

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/middleware"
)

// runtimeSessionReader is the server-owned mapping lookup (never client metadata).
type runtimeSessionReader interface {
	GetRuntimeSession(ctx context.Context, tenantID, streamSessionID string) (*domain.AIRuntimeSession, error)
}

// rejectP0DirectInput is the P0-FB-015 fail-closed gate for every direct
// input route. A P0 session is one whose server-owned runtime mapping carries
// the p0.execution.v1 contract. It returns ErrDirectInputDisabled and writes a
// structured audit line (actor, tenant, session, route) before any Runtime,
// LLM, TTS or transport call. A missing mapping is not a P0 session (the
// caller's own lookup reports not-found); any other lookup error fails closed.
func rejectP0DirectInput(ctx context.Context, sessions runtimeSessionReader, logger *slog.Logger, tenantID, streamSessionID, route string) error {
	if sessions == nil {
		return nil
	}
	tenantID, streamSessionID = strings.TrimSpace(tenantID), strings.TrimSpace(streamSessionID)
	session, err := sessions.GetRuntimeSession(ctx, tenantID, streamSessionID)
	if errors.Is(err, domain.ErrAIRuntimeSessionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if session == nil || session.Metadata["execution_contract"] != executioncontract.Version {
		return nil
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn("p0 direct input rejected",
		"audit_event", "direct_input_rejected",
		"reason", "direct_input_disabled",
		"route", route,
		"actor_id", middleware.GetUserID(ctx),
		"tenant_id", tenantID,
		"stream_session_id", streamSessionID,
	)
	return domain.ErrDirectInputDisabled
}

func (u *aiRuntimeControlUsecase) rejectDirectInput(ctx context.Context, tenantID, streamSessionID, route string) error {
	return rejectP0DirectInput(ctx, u.sessions, u.logger, tenantID, streamSessionID, route)
}
