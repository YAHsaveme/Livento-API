package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
)

// Same group as main.go minus the JWT parsing: Auth is replaced by seeding the context it would build, then the real
// WorkspaceContext decides membership.
func TestTTSVoicesRejectsUserWithoutMembership(t *testing.T) {
	h := NewAIRuntimeHandler(nil, nil)
	h.SetTTSVoices(ttsVoicesStub{available: true, voices: []domain.TTSVoice{{ID: "a", Name: "A"}}})
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}/ai-runtime", func(r chi.Router) {
		r.Use(middleware.WorkspaceContext)
		h.RegisterRoutes(r)
	})
	call := func(tenantIDs []string, roles map[string]string, target string) int {
		ctx := context.WithValue(context.Background(), middleware.UserIDKey, "user-1")
		ctx = context.WithValue(ctx, middleware.TenantIDsKey, tenantIDs)
		ctx = context.WithValue(ctx, middleware.TenantRolesKey, roles)
		req := httptest.NewRequest(http.MethodGet, "/workspaces/"+target+"/ai-runtime/tts-voices", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	member := map[string]string{"tenant-1": "viewer"}
	if code := call([]string{"tenant-1"}, member, "tenant-1"); code != http.StatusOK {
		t.Fatalf("member got %d", code)
	}
	if code := call([]string{"tenant-1"}, member, "tenant-2"); code != http.StatusForbidden {
		t.Fatalf("non-member got %d, want 403", code)
	}
}
