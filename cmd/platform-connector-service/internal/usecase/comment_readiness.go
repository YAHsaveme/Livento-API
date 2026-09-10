package usecase

import (
	"context"
	"fmt"
	"strings"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type SessionCommentReadinessService struct {
	repository domain.SessionCommentReadinessRepository
	clock      Clock
}

func NewSessionCommentReadinessService(repository domain.SessionCommentReadinessRepository, clock Clock) *SessionCommentReadinessService {
	if clock == nil {
		clock = realClock{}
	}
	return &SessionCommentReadinessService{repository: repository, clock: clock}
}

func (s *SessionCommentReadinessService) Get(ctx context.Context, tenantID, sessionID string) (*domain.SessionCommentReadiness, error) {
	tenantID = strings.TrimSpace(tenantID)
	sessionID = strings.TrimSpace(sessionID)
	if tenantID == "" || sessionID == "" {
		return nil, fmt.Errorf("%w: tenant_id and session_id are required", domain.ErrValidation)
	}
	if s.repository == nil {
		return nil, fmt.Errorf("comment readiness repository is not configured")
	}
	result, err := s.repository.GetSessionCommentReadiness(ctx, tenantID, sessionID, s.clock.Now())
	if err != nil {
		return nil, fmt.Errorf("load session comment readiness: %w", err)
	}
	return result, nil
}
