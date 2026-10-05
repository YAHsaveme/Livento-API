package http

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/executioncontract"
	"github.com/livento/livento/pkg/middleware"
)

type fakeOutcomes struct {
	calls int
	err   error
	gen   string
}

func (f *fakeOutcomes) ReadOutcomes(_ context.Context, _, _, gen string) (*usecase.MerchantOutcomes, error) {
	f.calls++
	f.gen = gen
	if f.err != nil {
		return nil, f.err
	}
	return &usecase.MerchantOutcomes{Schema: usecase.MerchantOutcomesSchema}, nil
}

func (f *fakeOutcomes) ReadCommand(_ context.Context, _, _, id, gen string) (*usecase.MerchantCommand, error) {
	f.calls++
	f.gen = gen
	if f.err != nil {
		return nil, f.err
	}
	return &usecase.MerchantCommand{Schema: usecase.MerchantCommandSchema, CommandID: id, State: "pending"}, nil
}

func serveOutcomes(reader usecase.MerchantOutcomesReader, role, user, path string) *httptest.ResponseRecorder {
	control := &rescueHandlerControl{}
	handler := NewAIRuntimeHandler(control, nil)
	if reader != nil {
		handler.SetMerchantOutcomes(reader)
	}
	router := chi.NewRouter()
	router.Route("/workspaces/{tenantID}", func(r chi.Router) { handler.RegisterRoutes(r) })
	ctx := context.WithValue(context.Background(), middleware.TenantRoleKey, role)
	if user != "" {
		ctx = context.WithValue(ctx, middleware.UserIDKey, user)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/workspaces/tenant-1/sessions/business-1"+path, nil).WithContext(ctx))
	return rec
}

func TestMerchantOutcomesRoutesDisabledByDefault(t *testing.T) {
	for _, path := range []string{"/outcomes?expected_generation=g1", "/execution/commands/c1?expected_generation=g1"} {
		rec := serveOutcomes(nil, "member", "u1", path)
		if rec.Code != 503 || rec.Header().Get("Cache-Control") != "private, no-store" || !strings.Contains(rec.Body.String(), "MERCHANT_OUTCOMES_DISABLED") || strings.Contains(rec.Body.String(), "UNAVAILABLE") {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestMerchantOutcomesRoutesEnabledContract(t *testing.T) {
	reader := &fakeOutcomes{}
	rec := serveOutcomes(reader, "member", "u1", "/outcomes?expected_generation=g1")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "private, no-store" || reader.gen != "g1" || !strings.Contains(rec.Body.String(), "p0.merchant_outcomes.v1") {
		t.Fatalf("outcomes: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	rec = serveOutcomes(reader, "viewer", "u1", "/execution/commands/c1?expected_generation=g2")
	if rec.Code != 200 || reader.gen != "g2" || rec.Header().Get("Cache-Control") != "private, no-store" || !strings.Contains(rec.Body.String(), `"command_id":"c1"`) {
		t.Fatalf("command: %d %s", rec.Code, rec.Body.String())
	}
	if rec := serveOutcomes(reader, "member", "", "/outcomes?expected_generation=g1"); rec.Code != 401 {
		t.Fatalf("authentication is required: %d", rec.Code)
	}
}

func TestMerchantOutcomesErrorsAreDistinct(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{&usecase.MerchantOutcomesStaleError{Current: "g9"}, 409, `"code":"stale_generation"`},
		{usecase.ErrMerchantOutcomesBadRequest, 400, "VALIDATION_ERROR"},
		{domain.ErrAIRuntimeSessionNotFound, 404, "AI_RUNTIME_SESSION_NOT_FOUND"},
		{usecase.ErrMerchantOutcomesUnavailable, 503, "MERCHANT_OUTCOMES_UNAVAILABLE"},
		{errors.New("pq: password=hunter2"), 503, "MERCHANT_OUTCOMES_UNAVAILABLE"},
		{domain.ErrAIRuntimeUnavailable, 501, "UNSUPPORTED_CAPABILITY"},
	}
	for _, c := range cases {
		rec := serveOutcomes(&fakeOutcomes{err: c.err}, "member", "u1", "/outcomes?expected_generation=g1")
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.code) || strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "MERCHANT_OUTCOMES_DISABLED") {
			t.Fatalf("%v: %d %s", c.err, rec.Code, rec.Body.String())
		}
	}
	rec := serveOutcomes(&fakeOutcomes{err: &usecase.MerchantOutcomesStaleError{Current: "g9"}}, "member", "u1", "/outcomes?expected_generation=g1")
	if !strings.Contains(rec.Body.String(), `"current_generation":"g9"`) {
		t.Fatalf("stale body: %s", rec.Body.String())
	}
}

func TestMerchantOutcomesCapabilityOnlyWhenEnabled(t *testing.T) {
	caps := executioncontract.Capabilities{Version: executioncontract.Version, Available: []string{"command.start"}}
	off := NewAIRuntimeHandler(&rescueHandlerControl{}, nil)
	if got := off.withOutcomesCapability(caps); len(got.Available) != 1 {
		t.Fatalf("disabled must not advertise: %+v", got)
	}
	on := NewAIRuntimeHandler(&rescueHandlerControl{}, nil)
	on.SetMerchantOutcomes(&fakeOutcomes{})
	got := on.withOutcomesCapability(caps)
	if len(got.Available) != 2 || got.Available[1] != "merchant.outcomes.v1" || len(caps.Available) != 1 {
		t.Fatalf("enabled must advertise without mutating the Runtime list: %+v %+v", got, caps)
	}
}
