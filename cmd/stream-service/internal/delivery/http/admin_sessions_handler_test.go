package httpdelivery

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/stream-service/internal/domain"
	"github.com/livento/livento/cmd/stream-service/internal/usecase"
)

func TestAdminForceEndTellsARunningSessionFromAFinishedOne(t *testing.T) {
	path := "/admin/sessions/" + adminTenant + "/" + adminSession + "/force-end"
	run := adminCall(NewInternalAdminSessionsHandler(&stopRecorder{err: usecase.ErrEmergencyStopUseCommand}, fakeLister{}, "s3cret", nil), "POST", path, "s3cret", `{"reason":"x"}`)
	done := adminCall(NewInternalAdminSessionsHandler(&stopRecorder{err: domain.ErrTerminalSession}, fakeLister{}, "s3cret", nil), "POST", path, "s3cret", `{"reason":"x"}`)
	if !strings.Contains(run.Body.String(), "SESSION_STILL_RUNNING") || strings.Contains(done.Body.String(), "SESSION_STILL_RUNNING") {
		t.Fatalf("%s | %s", run.Body.String(), done.Body.String())
	}
}

type stopRecorder struct {
	domain.StreamUsecase
	err    error
	called int
	got    domain.EmergencyStopSessionRequest
	actor  string
}

func (s *stopRecorder) EmergencyStop(_ context.Context, tenantID, sessionID, actorID string, req domain.EmergencyStopSessionRequest) (*domain.StreamSession, error) {
	s.called++
	s.got, s.actor = req, actorID
	if s.err != nil {
		return nil, s.err
	}
	return &domain.StreamSession{ID: sessionID, TenantID: tenantID, Status: domain.StatusEnding}, nil
}

type fakeLister struct{ rows []OpenSession }

func (f fakeLister) ListOpenSessions(context.Context, int) ([]OpenSession, error) { return f.rows, nil }

const (
	adminTenant  = "2734ae9b-656b-4f77-85cc-9839124fc161"
	adminSession = "163a26e8-0000-4000-8000-000000000001"
)

func adminCall(h *InternalAdminSessionsHandler, method, path, secret, body string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	h.RegisterRoutes(r)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if secret != "" {
		req.Header.Set("X-Livento-Internal-Secret", secret)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestAdminSessionsRequireTheInternalSecret(t *testing.T) {
	h := NewInternalAdminSessionsHandler(&stopRecorder{}, fakeLister{}, "s3cret", nil)
	for _, secret := range []string{"", "wrong"} {
		if rec := adminCall(h, "GET", "/admin/open-sessions", secret, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("list with secret %q: %d", secret, rec.Code)
		}
		if rec := adminCall(h, "POST", "/admin/sessions/"+adminTenant+"/"+adminSession+"/force-end", secret, `{"reason":"x"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("force-end with secret %q: %d", secret, rec.Code)
		}
	}
	empty := NewInternalAdminSessionsHandler(&stopRecorder{}, fakeLister{}, "", nil)
	if rec := adminCall(empty, "GET", "/admin/open-sessions", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("an unset secret must never authorize: %d", rec.Code)
	}
}

func TestAdminListReturnsAnEmptyArrayNotNull(t *testing.T) {
	h := NewInternalAdminSessionsHandler(&stopRecorder{}, fakeLister{}, "s3cret", nil)
	rec := adminCall(h, "GET", "/admin/open-sessions", "s3cret", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"sessions":[]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestAdminForceEndValidatesAndDelegatesToEmergencyStop(t *testing.T) {
	stop := &stopRecorder{}
	h := NewInternalAdminSessionsHandler(stop, fakeLister{}, "s3cret", nil)
	path := "/admin/sessions/" + adminTenant + "/" + adminSession + "/force-end"
	for name, c := range map[string]struct{ path, body string }{
		"no reason":    {path, `{}`},
		"long reason":  {path, `{"reason":"` + strings.Repeat("x", 201) + `"}`},
		"bad tenant":   {"/admin/sessions/nope/" + adminSession + "/force-end", `{"reason":"x"}`},
		"bad session":  {"/admin/sessions/" + adminTenant + "/nope/force-end", `{"reason":"x"}`},
		"unknown json": {path, `{"reason":"x","extra":1}`},
	} {
		if rec := adminCall(h, "POST", c.path, "s3cret", c.body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if stop.called != 0 {
		t.Fatalf("invalid requests must not stop anything: %d", stop.called)
	}
	rec := adminCall(h, "POST", path, "s3cret", `{"reason":"  phiên treo  "}`)
	if rec.Code != 200 || stop.called != 1 || stop.got.Reason != "phiên treo" || stop.got.Source != "platform_admin" || stop.actor != "platform-admin" {
		t.Fatalf("%d %s %+v %q", rec.Code, rec.Body.String(), stop.got, stop.actor)
	}
}

func TestAdminForceEndMapsErrors(t *testing.T) {
	path := "/admin/sessions/" + adminTenant + "/" + adminSession + "/force-end"
	for name, c := range map[string]struct {
		err  error
		code int
	}{
		"missing":  {domain.ErrSessionNotFound, 404},
		"terminal": {domain.ErrTerminalSession, 409},
		"running":  {usecase.ErrEmergencyStopUseCommand, 409},
		"other":    {errors.New("boom"), 500},
	} {
		h := NewInternalAdminSessionsHandler(&stopRecorder{err: c.err}, fakeLister{}, "s3cret", nil)
		if rec := adminCall(h, "POST", path, "s3cret", `{"reason":"x"}`); rec.Code != c.code || strings.Contains(rec.Body.String(), "boom") {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}
