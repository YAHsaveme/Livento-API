package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/middleware"
)

// directInputControl rejects every direct-input route like a P0 session and
// counts how many reached the use case.
type directInputControl struct {
	domain.AIRuntimeControlUsecase
	calls int
}

func (c *directInputControl) Events(context.Context, string, string, domain.AIRuntimeEventsRequest) (*domain.AIRuntimeEventsResponse, error) {
	c.calls++
	return nil, domain.ErrDirectInputDisabled
}
func (c *directInputControl) Chat(context.Context, string, string, domain.AIRuntimeChatRequest) (*domain.AIRuntimeChatResponse, error) {
	c.calls++
	return nil, domain.ErrDirectInputDisabled
}
func (c *directInputControl) Ingest(context.Context, string, string, domain.AIRuntimeIngestRequest) (map[string]any, error) {
	c.calls++
	return nil, domain.ErrDirectInputDisabled
}
func (c *directInputControl) Say(context.Context, string, string, domain.AIRuntimeSayRequest) (*domain.AIRuntimeSayResponse, error) {
	c.calls++
	return nil, domain.ErrDirectInputDisabled
}
func (c *directInputControl) Attach(context.Context, string, string, domain.AIRuntimeAttachRequest) (map[string]any, error) {
	c.calls++
	return nil, domain.ErrDirectInputDisabled
}
func (c *directInputControl) CreatePlan(context.Context, string, string, domain.AIRuntimePlanRequest) (*domain.AIRuntimePlanResponse, error) {
	c.calls++
	return nil, domain.ErrDirectInputDisabled
}

type directInputAvatarControl struct {
	domain.LiveAvatarControlUsecase
	calls int
}

func (c *directInputAvatarControl) Speak(context.Context, string, string, domain.LiveAvatarSpeakRequest) (*domain.LiveAvatarSpeechResult, error) {
	c.calls++
	return nil, domain.ErrDirectInputDisabled
}
func (c *directInputAvatarControl) Chat(context.Context, string, string, domain.LiveAvatarChatRequest) (*domain.LiveAvatarSpeechResult, error) {
	c.calls++
	return nil, domain.ErrDirectInputDisabled
}

func serveDirect(register func(chi.Router), role, path, body string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}", register)
	ctx := context.WithValue(context.Background(), middleware.TenantRoleKey, role)
	ctx = context.WithValue(ctx, middleware.UserIDKey, "user-1")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/workspaces/tenant-1/"+path, strings.NewReader(body)).WithContext(ctx))
	return rec
}

func assertTypedRejection(t *testing.T, name string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusConflict {
		t.Fatalf("%s: status %d, want 409 (never 2xx): %s", name, rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if !strings.Contains(rec.Body.String(), "DIRECT_INPUT_DISABLED") || strings.Contains(rec.Body.String(), `"accepted"`) {
		t.Fatalf("%s: untyped or accepted-shaped body: %s", name, rec.Body.String())
	}
}

func TestP0DirectInputHTTPRoutesReturnTypedNon2xx(t *testing.T) {
	routes := map[string]string{
		"events":      `{"events":[{"event_id":"e","platform":"facebook","source_stream_id":"s","occurred_at":1,"type":"viewer.comment","payload":{"text":"hi"}}]}`,
		"chat":        `{"text":"hello","author":"viewer"}`,
		"ingest":      `{"comments":[{"text":"hello"}]}`,
		"say":         `{"text":"free text","generate":true}`,
		"attach":      `{"products":[{"id":"p","name":"n"}]}`,
		"plan/create": `{"products":[{"id":"p","name":"n"}]}`,
	}
	for route, body := range routes {
		for _, role := range []string{"owner", "admin"} {
			control := &directInputControl{}
			rec := serveDirect(func(r chi.Router) { NewAIRuntimeHandler(control, nil).RegisterRoutes(r) }, role, "sessions/business-1/"+route, body)
			assertTypedRejection(t, role+" "+route, rec)
			if control.calls != 1 {
				t.Fatalf("%s %s: use case calls=%d", role, route, control.calls)
			}
		}
		// Non-operator roles never reach the use case.
		control := &directInputControl{}
		if rec := serveDirect(func(r chi.Router) { NewAIRuntimeHandler(control, nil).RegisterRoutes(r) }, "member", "sessions/business-1/"+route, body); rec.Code != 403 || control.calls != 0 {
			t.Fatalf("member %s: %d calls=%d", route, rec.Code, control.calls)
		}
	}
}

func TestP0LiveAvatarSpeakChatHTTPReturnTypedNon2xx(t *testing.T) {
	for route, body := range map[string]string{"speak": `{"text":"hello"}`, "chat": `{"message":"hello"}`} {
		control := &directInputAvatarControl{}
		rec := serveDirect(func(r chi.Router) { NewLiveAvatarHandler(control).RegisterRoutes(r) }, "owner", "sessions/business-1/"+route, body)
		assertTypedRejection(t, "live-avatar "+route, rec)
		if control.calls != 1 {
			t.Fatalf("%s: calls=%d", route, control.calls)
		}
	}
}
