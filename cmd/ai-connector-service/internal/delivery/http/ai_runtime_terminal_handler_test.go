package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

type fakeTerminalRepo struct {
	calls  int
	record func(executioncontract.TerminalRecord) (domain.TerminalRecordResult, error)
	read   func() (*domain.StoredTerminal, error)
}

func (f *fakeTerminalRepo) RecordTerminal(_ context.Context, r executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) {
	f.calls++
	return f.record(r)
}
func (f *fakeTerminalRepo) GetTerminal(context.Context, string, string, string) (*domain.StoredTerminal, error) {
	f.calls++
	return f.read()
}
func (f *fakeTerminalRepo) LatestTerminal(context.Context, string, string) (*domain.StoredTerminal, error) {
	f.calls++
	return f.read()
}

func terminalHandlerRouter(repo domain.TerminalOutcomeRepository, enabled bool, secret string) nethttp.Handler {
	r := chi.NewRouter()
	r.Route("/internal/v1/execution-terminal", NewAIRuntimeTerminalHandler(repo, enabled, secret).RegisterRoutes)
	return r
}

func handlerRecord() executioncontract.TerminalRecord {
	at := time.Date(2026, 9, 30, 0, 0, 6, 0, time.UTC)
	return executioncontract.TerminalRecord{
		Identity:      executioncontract.Identity{TenantID: uuid.NewString(), BusinessSessionID: uuid.NewString(), RuntimeSessionID: "rt-1", Generation: "g-1"},
		TerminalPhase: executioncontract.Ended, ReasonCode: executioncontract.ReasonNormalEnd, BusinessOutcome: executioncontract.OutcomeEnded,
		Source: executioncontract.SourceRuntime, TerminalAt: at, RecordedAt: at, Cleanup: executioncontract.Cleanup{Status: executioncontract.CleanupPending},
	}.Seal()
}

func call(h nethttp.Handler, method, path, secret string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if secret != "" {
		req.Header.Set("X-Livento-Internal-Secret", secret)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTerminalReceiverRejectsEveryCallUntilEnabledAndConfigured(t *testing.T) {
	good, _ := json.Marshal(handlerRecord())
	readPath := "/internal/v1/execution-terminal/tenants/" + uuid.NewString() + "/sessions/" + uuid.NewString()
	for _, tc := range []struct {
		name            string
		enabled         bool
		secret, present string
	}{
		{"disabled with the correct secret", false, "s3cret", "s3cret"},
		{"disabled without a secret", false, "", ""},
		{"enabled but no secret configured", true, "", "anything"},
		{"enabled, nil secret presented", true, "", ""},
	} {
		repo := &fakeTerminalRepo{
			record: func(executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) {
				return domain.TerminalRecordResult{}, nil
			},
			read: func() (*domain.StoredTerminal, error) { return &domain.StoredTerminal{}, nil },
		}
		h := terminalHandlerRouter(repo, tc.enabled, tc.secret)
		for _, c := range []struct{ method, path string }{
			{"POST", "/internal/v1/execution-terminal/records"},
			{"GET", readPath},
			{"GET", readPath + "/generations/g-1"},
		} {
			if rec := call(h, c.method, c.path, tc.present, good); rec.Code != nethttp.StatusServiceUnavailable {
				t.Errorf("%s %s %s: status %d, want 503", tc.name, c.method, c.path, rec.Code)
			}
		}
		if repo.calls != 0 {
			t.Errorf("%s: the repository was reached", tc.name)
		}
	}
	if rec := call(terminalHandlerRouter(nil, true, "s3cret"), "POST", "/internal/v1/execution-terminal/records", "s3cret", good); rec.Code != nethttp.StatusServiceUnavailable {
		t.Errorf("nil repository: %d", rec.Code)
	}
}

func TestTerminalReceiverAuthenticatesAndMapsOutcomes(t *testing.T) {
	record := handlerRecord()
	body, _ := json.Marshal(record)
	stored := domain.StoredTerminal{TerminalRecord: record}
	var next func() (domain.TerminalRecordResult, error)
	repo := &fakeTerminalRepo{record: func(executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) { return next() }}
	h := terminalHandlerRouter(repo, true, "s3cret")
	path := "/internal/v1/execution-terminal/records"

	if rec := call(h, "POST", path, "", body); rec.Code != nethttp.StatusUnauthorized {
		t.Fatalf("missing secret: %d", rec.Code)
	}
	if rec := call(h, "POST", path, "wrong", body); rec.Code != nethttp.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", rec.Code)
	}
	if repo.calls != 0 {
		t.Fatal("unauthenticated call reached the repository")
	}

	for _, tc := range []struct {
		name   string
		result domain.TerminalRecordResult
		err    error
		status int
		code   string
	}{
		{"created", domain.TerminalRecordResult{Status: "created", Record: stored}, nil, nethttp.StatusCreated, ""},
		{"replayed", domain.TerminalRecordResult{Status: "replayed", Record: stored}, nil, nethttp.StatusOK, ""},
		{"already terminal", domain.TerminalRecordResult{}, &domain.TerminalRejection{Reason: executioncontract.ReasonAlreadyTerminal, Audit: executioncontract.AuditLateSuccess, Existing: stored}, nethttp.StatusConflict, "already_terminal"},
		{"stale generation", domain.TerminalRecordResult{}, domain.ErrTerminalStaleGeneration, nethttp.StatusConflict, "stale_generation"},
		{"binding mismatch", domain.TerminalRecordResult{}, domain.ErrTerminalBindingMismatch, nethttp.StatusConflict, "binding_mismatch"},
		{"unknown session", domain.TerminalRecordResult{}, domain.ErrTerminalUnknownSession, nethttp.StatusNotFound, ""},
		{"invalid", domain.TerminalRecordResult{}, executioncontract.ErrInvalidTerminalRecord, nethttp.StatusUnprocessableEntity, ""},
		{"store down", domain.TerminalRecordResult{}, errors.New("connection refused"), nethttp.StatusServiceUnavailable, ""},
	} {
		next = func() (domain.TerminalRecordResult, error) { return tc.result, tc.err }
		rec := call(h, "POST", path, "s3cret", body)
		if rec.Code != tc.status {
			t.Errorf("%s: status %d, want %d (%s)", tc.name, rec.Code, tc.status, rec.Body.String())
		}
		if tc.code != "" && !strings.Contains(rec.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%s: body %s lacks code %s", tc.name, rec.Body.String(), tc.code)
		}
		if strings.Contains(rec.Body.String(), "connection refused") {
			t.Errorf("%s: a store error leaked to the caller", tc.name)
		}
	}
}

func TestTerminalReceiverBoundsAndValidatesTheBody(t *testing.T) {
	repo := &fakeTerminalRepo{record: func(r executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) {
		return domain.TerminalRecordResult{Status: "created"}, nil
	}}
	h := terminalHandlerRouter(repo, true, "s3cret")
	path := "/internal/v1/execution-terminal/records"
	good, _ := json.Marshal(handlerRecord())

	huge := append([]byte(`{"pad":"`), bytes.Repeat([]byte("a"), terminalCallbackMaxBytes)...)
	huge = append(huge, []byte(`"}`)...)
	if rec := call(h, "POST", path, "s3cret", huge); rec.Code != nethttp.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: %d", rec.Code)
	}
	if rec := call(h, "POST", path, "s3cret", []byte(`{not json`)); rec.Code != nethttp.StatusBadRequest {
		t.Errorf("malformed body: %d", rec.Code)
	}
	if rec := call(h, "POST", path, "s3cret", append(append([]byte{}, good...), []byte(` {}`)...)); rec.Code != nethttp.StatusBadRequest {
		t.Errorf("trailing data: %d", rec.Code)
	}
	if repo.calls != 0 {
		t.Error("an invalid body reached the repository")
	}
	// Unknown fields are ignored: new producers may add fields (additive evolution).
	var withExtra map[string]any
	_ = json.Unmarshal(good, &withExtra)
	withExtra["future_field"] = "ok"
	extra, _ := json.Marshal(withExtra)
	if rec := call(h, "POST", path, "s3cret", extra); rec.Code != nethttp.StatusCreated {
		t.Errorf("unknown field must be ignored: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTerminalReaderValidatesIdentifiersAndMapsNotFound(t *testing.T) {
	var result *domain.StoredTerminal
	var err error
	repo := &fakeTerminalRepo{read: func() (*domain.StoredTerminal, error) { return result, err }}
	h := terminalHandlerRouter(repo, true, "s3cret")
	base := "/internal/v1/execution-terminal/tenants/"
	ok := base + uuid.NewString() + "/sessions/" + uuid.NewString()

	if rec := call(h, "GET", base+"not-a-uuid/sessions/"+uuid.NewString(), "s3cret", nil); rec.Code != nethttp.StatusBadRequest {
		t.Errorf("tenant id: %d", rec.Code)
	}
	if rec := call(h, "GET", base+uuid.NewString()+"/sessions/x", "s3cret", nil); rec.Code != nethttp.StatusBadRequest {
		t.Errorf("session id: %d", rec.Code)
	}
	if rec := call(h, "GET", ok+"/generations/"+strings.Repeat("g", 256), "s3cret", nil); rec.Code != nethttp.StatusBadRequest {
		t.Errorf("overlong generation: %d", rec.Code)
	}
	if repo.calls != 0 {
		t.Error("an invalid identifier reached the repository")
	}
	result, err = nil, domain.ErrTerminalNotFound
	if rec := call(h, "GET", ok, "s3cret", nil); rec.Code != nethttp.StatusNotFound {
		t.Errorf("not found: %d", rec.Code)
	}
	result, err = &domain.StoredTerminal{TerminalRecord: handlerRecord()}, nil
	rec := call(h, "GET", ok+"/generations/g-1", "s3cret", nil)
	if rec.Code != nethttp.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("read: %d %v", rec.Code, rec.Header())
	}
}

func TestTerminalReceiverRejectsApiSupervisorRecordsFromTheCallbackRoute(t *testing.T) {
	repo := &fakeTerminalRepo{record: func(executioncontract.TerminalRecord) (domain.TerminalRecordResult, error) {
		t.Fatal("a supervisor record must never reach the repository through the Runtime-facing route")
		return domain.TerminalRecordResult{}, nil
	}}
	rec := handlerRecord()
	class := executioncontract.FailureRuntimeLost
	rec.TerminalPhase, rec.ReasonCode, rec.BusinessOutcome, rec.FailureClass, rec.Source =
		executioncontract.Failed, executioncontract.ReasonExecutionFailed, executioncontract.OutcomeFailed, &class, executioncontract.SourceAPISupervisor
	rec = rec.Seal()
	body, _ := json.Marshal(rec)
	h := terminalHandlerRouter(repo, true, "s3cret")
	if out := call(h, nethttp.MethodPost, "/internal/v1/execution-terminal/records", "s3cret", body); out.Code != nethttp.StatusForbidden {
		t.Fatalf("status = %d, want 403", out.Code)
	}
}
