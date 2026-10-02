package http

// HTTP-level checks of POST .../execution-probe: secret check, response shape,
// error mapping (adopted from the final-heads 3 review repro).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

type probeControl struct {
	domain.AIRuntimeControlUsecase
	state           string
	err             error
	calls           int
	tenant, session string
}

func (p *probeControl) ProbeExecution(_ context.Context, tenant, session string) (string, error) {
	p.calls++
	p.tenant, p.session = tenant, session
	return p.state, p.err
}

type noProbeControl struct{ domain.AIRuntimeControlUsecase }

func doProbe(h http.Handler, method, secret string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/sessions/t-1/s-1/execution-probe", nil)
	if secret != "" {
		req.Header.Set("X-Livento-Internal-Secret", secret)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestExecutionProbeRoute(t *testing.T) {
	build := func(c domain.AIRuntimeControlUsecase, op, media string) http.Handler {
		r := chi.NewRouter()
		NewAIRuntimeOperatorHandler(nil, c, op, media).RegisterRoutes(r)
		return r
	}
	pc := &probeControl{state: "alive"}
	h := build(pc, "operator-secret", "media-secret")
	for name, secret := range map[string]string{"none": "", "wrong": "x", "operator": "operator-secret", "bearer-ish": "Bearer media-secret"} {
		if rec := doProbe(h, http.MethodPost, secret); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s secret: %d want 401", name, rec.Code)
		}
	}
	if pc.calls != 0 {
		t.Fatalf("prober reached %d times without a valid secret", pc.calls)
	}
	if rec := doProbe(h, http.MethodGet, "media-secret"); rec.Code == http.StatusOK {
		t.Errorf("GET allowed")
	}
	rec := doProbe(h, http.MethodPost, "media-secret")
	var body struct{ Data struct{ State string } }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Data.State != "alive" || pc.tenant != "t-1" || pc.session != "s-1" {
		t.Fatalf("ok path: %d %s tenant=%s session=%s", rec.Code, rec.Body.String(), pc.tenant, pc.session)
	}
	t.Logf("200 body=%s", rec.Body.String())
	pc.err = domain.ErrAIRuntimeSessionNotFound
	rec = doProbe(h, http.MethodPost, "media-secret")
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body.Data.State != "unreachable" {
		t.Fatalf("session not found: %d %s", rec.Code, rec.Body.String())
	}
	pc.err = errors.New("db down")
	if rec = doProbe(h, http.MethodPost, "media-secret"); rec.Code != http.StatusBadGateway {
		t.Fatalf("error: %d", rec.Code)
	}
	if rec = doProbe(build(&noProbeControl{}, "o", "media-secret"), http.MethodPost, "media-secret"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no prober: %d", rec.Code)
	}
	if rec = doProbe(build(nil, "o", "media-secret"), http.MethodPost, "media-secret"); rec.Code == http.StatusOK {
		t.Fatalf("nil control: %d", rec.Code)
	} else {
		t.Logf("nil control: %d", rec.Code)
	}
	if rec = doProbe(build(pc, "o", ""), http.MethodPost, "anything"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("empty media secret: %d", rec.Code)
	}
}
