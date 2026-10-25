package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
)

type liveFollowHandlerControl struct {
	domain.AIRuntimeControlUsecase
	body               json.RawMessage
	err                error
	tenantID, streamID string
}

func (c *liveFollowHandlerControl) GetLiveFollow(_ context.Context, tenantID, streamID string) (json.RawMessage, error) {
	c.tenantID, c.streamID = tenantID, streamID
	return c.body, c.err
}

func serveLiveFollow(control domain.AIRuntimeControlUsecase, userID string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}", func(r chi.Router) { NewAIRuntimeHandler(control, nil).RegisterRoutes(r) })
	// A plain member (no owner/admin role) must be able to read it.
	ctx := context.WithValue(context.Background(), middleware.TenantRoleKey, "viewer")
	if userID != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, userID)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/workspaces/tenant-1/sessions/stream-1/live-follow", nil).WithContext(ctx))
	return rec
}

func TestLiveFollowHandlerReturnsSnapshotToAnyMember(t *testing.T) {
	control := &liveFollowHandlerControl{body: json.RawMessage(`{"schema_version":1,"enabled":true,"future_field":7}`)}
	rec := serveLiveFollow(control, "user-1")
	if rec.Code != 200 || control.tenantID != "tenant-1" || control.streamID != "stream-1" {
		t.Fatalf("%d %+v", rec.Code, control)
	}
	if !strings.Contains(rec.Body.String(), `"future_field":7`) || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("body=%s cache=%q", rec.Body.String(), rec.Header().Get("Cache-Control"))
	}
}

func TestLiveFollowHandlerNeedsAuthenticatedUser(t *testing.T) {
	control := &liveFollowHandlerControl{body: json.RawMessage(`{}`)}
	if rec := serveLiveFollow(control, ""); rec.Code != 401 || control.streamID != "" {
		t.Fatalf("%d", rec.Code)
	}
}

func TestLiveFollowHandlerErrorsLeakNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		code int
		text string
	}{
		"mismatch":    {usecase.ErrLiveFollowSessionMismatch, 409, "LIVE_FOLLOW_SESSION_MISMATCH"},
		"runtime 500": {&usecase.AIRuntimeHTTPError{StatusCode: 500, Detail: "secret internal detail 10.0.0.5"}, 503, "LIVE_FOLLOW_UNAVAILABLE"},
		"timeout":     {context.DeadlineExceeded, 503, "LIVE_FOLLOW_UNAVAILABLE"},
		"other":       {errors.New("dial tcp 10.0.0.5:8800: refused"), 503, "LIVE_FOLLOW_UNAVAILABLE"},
	} {
		rec := serveLiveFollow(&liveFollowHandlerControl{err: tc.err}, "user-1")
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.text) || strings.Contains(rec.Body.String(), "10.0.0.5") || strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}
