package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
)

type commentReadinessRepositoryStub struct {
	result    *domain.SessionCommentReadiness
	err       error
	tenantID  string
	sessionID string
	now       time.Time
}

func (r *commentReadinessRepositoryStub) GetSessionCommentReadiness(_ context.Context, tenantID, sessionID string, now time.Time) (*domain.SessionCommentReadiness, error) {
	r.tenantID = tenantID
	r.sessionID = sessionID
	r.now = now
	return r.result, r.err
}

type commentReadinessClock struct{ now time.Time }

func (c commentReadinessClock) Now() time.Time { return c.now }

func TestSessionCommentReadinessUsesAuthorizedRouteOwnership(t *testing.T) {
	now := time.Date(2026, time.August, 26, 10, 0, 0, 0, time.UTC)
	repository := &commentReadinessRepositoryStub{result: &domain.SessionCommentReadiness{State: domain.CommentReadinessReady}}
	service := NewSessionCommentReadinessService(repository, commentReadinessClock{now: now})

	result, err := service.Get(context.Background(), " tenant-1 ", " session-1 ")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if result.State != domain.CommentReadinessReady {
		t.Fatalf("state = %q", result.State)
	}
	if repository.tenantID != "tenant-1" || repository.sessionID != "session-1" || !repository.now.Equal(now) {
		t.Fatalf("repository arguments = (%q, %q, %s)", repository.tenantID, repository.sessionID, repository.now)
	}
}

func TestSessionCommentReadinessRejectsMissingOwnership(t *testing.T) {
	service := NewSessionCommentReadinessService(&commentReadinessRepositoryStub{}, commentReadinessClock{})
	if _, err := service.Get(context.Background(), "tenant-1", " "); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Get() error = %v, want validation error", err)
	}
}
