package http

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	"github.com/livento/livento/pkg/middleware"
)

type draftsStub struct {
	usecase.MerchantPreparationManager
	calls int
	err   error
}

func (s *draftsStub) SaveDrafts(context.Context, string, string, []usecase.MerchantDraft) (map[string]any, error) {
	s.calls++
	return map[string]any{"ok": true}, s.err
}

func putDrafts(t *testing.T, stub *draftsStub, body string) *httptest.ResponseRecorder {
	t.Helper()
	h := NewAIRuntimeHandler(nil, nil)
	h.SetMerchantPreparation(stub)
	router := chi.NewRouter()
	router.Put("/tenants/{tenantID}/sessions/{sessionID}/merchant-preparation/drafts", h.SaveMerchantDrafts)
	req := httptest.NewRequest(http.MethodPut, "/tenants/t1/sessions/s1/merchant-preparation/drafts", strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "user-1"))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func partsBody(n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = `{"display_text":"x"}`
	}
	return `{"drafts":[{"product_id":"p","expected_version_id":"script_version:00112233aabb","parts":[` + strings.Join(parts, ",") + `]}]}`
}

func TestSaveDraftsPartsLimitAtHTTPBoundary(t *testing.T) {
	for _, tc := range []struct{ n, want int }{{200, 200}, {201, 400}, {300, 400}, {301, 400}} {
		stub := &draftsStub{}
		if rec := putDrafts(t, stub, partsBody(tc.n)); rec.Code != tc.want {
			t.Fatalf("%d parts: %d %s", tc.n, rec.Code, rec.Body.String())
		}
	}
}

func TestSaveDraftsMultipleStructuredDraftsRejectedBeforeRuntime(t *testing.T) {
	stub := &draftsStub{}
	body := `{"drafts":[{"product_id":"p","expected_version_id":"script_version:00112233aabb","parts":[{"display_text":"x"}]},{"product_id":"q","display_text":"y"}]}`
	if rec := putDrafts(t, stub, body); rec.Code != http.StatusBadRequest || stub.calls != 0 {
		t.Fatalf("%d calls=%d", rec.Code, stub.calls)
	}
}

func TestSaveDraftsRejectsClientSource(t *testing.T) {
	stub := &draftsStub{}
	body := `{"drafts":[{"product_id":"p","expected_version_id":"script_version:00112233aabb","parts":[{"display_text":"x","source":"llm"}]}]}`
	if rec := putDrafts(t, stub, body); rec.Code != http.StatusBadRequest || stub.calls != 0 {
		t.Fatalf("%d calls=%d", rec.Code, stub.calls)
	}
}

func TestSaveDraftsMapsRuntimeOutcomes(t *testing.T) {
	for detail, want := range map[string][2]string{
		"stale_revision":     {"409", "SCRIPT_STALE_REVISION"},
		"illegal_transition": {"409", "SCRIPT_ILLEGAL_TRANSITION"},
		"invalid_parts":      {"400", "SCRIPT_INVALID_PARTS"},
	} {
		stub := &draftsStub{err: &usecase.AIRuntimeHTTPError{StatusCode: 422, Detail: `{"code":"` + detail + `"}`}}
		rec := putDrafts(t, stub, partsBody(1))
		if fmt.Sprint(rec.Code) != want[0] || !strings.Contains(rec.Body.String(), want[1]) || !strings.Contains(rec.Body.String(), detail) {
			t.Fatalf("%s -> %d %s", detail, rec.Code, rec.Body.String())
		}
	}
	// other upstream failures keep the generic mapping
	stub := &draftsStub{err: &usecase.AIRuntimeHTTPError{StatusCode: 500, Detail: "boom"}}
	if rec := putDrafts(t, stub, partsBody(1)); !strings.Contains(rec.Body.String(), "AI_RUNTIME_UPSTREAM_ERROR") && rec.Code < 500 {
		t.Fatalf("generic mapping lost: %d %s", rec.Code, rec.Body.String())
	}
}

type regenStub struct {
	usecase.MerchantPreparationManager
	got usecase.MerchantPartRequest
	err error
}

func (s *regenStub) RegeneratePart(_ context.Context, _, _ string, req usecase.MerchantPartRequest) (map[string]any, error) {
	s.got = req
	return map[string]any{"workflow_id": "w"}, s.err
}

func postRegen(t *testing.T, stub *regenStub, body string) *httptest.ResponseRecorder {
	t.Helper()
	h := NewAIRuntimeHandler(nil, nil)
	h.SetMerchantPreparation(stub)
	router := chi.NewRouter()
	router.Post("/tenants/{tenantID}/sessions/{sessionID}/merchant-preparation/regenerate-part", h.RegenerateMerchantPart)
	req := httptest.NewRequest(http.MethodPost, "/tenants/t1/sessions/s1/merchant-preparation/regenerate-part", strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), middleware.UserIDKey, "user-1"))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestRegeneratePartBodyReachesManagerWithPartIDAndIntent(t *testing.T) {
	stub := &regenStub{}
	rec := postRegen(t, stub, `{"product_id":"p","segment_index":2,"version_id":"script_version:00112233aabb","idempotency_key":"k","part_id":"part:00112233aabb","intent":"recap"}`)
	if rec.Code != http.StatusAccepted || stub.got.PartID != "part:00112233aabb" || stub.got.Intent != "recap" {
		t.Fatalf("%d %s %+v", rec.Code, rec.Body.String(), stub.got)
	}
}

func TestRegeneratePartKeepsRuntimeJobCodes(t *testing.T) {
	for _, code := range []string{"stale_revision", "idempotency_conflict", "part_facts_changed", "part_brief_unavailable"} {
		stub := &regenStub{err: &usecase.AIRuntimeHTTPError{StatusCode: 409, Detail: `{"error":{"code":"` + code + `","message":"secret"}}`}}
		rec := postRegen(t, stub, `{"product_id":"p","segment_index":2,"version_id":"v","idempotency_key":"k"}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "SCRIPT_"+strings.ToUpper(code)) || strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("%s -> %d %s", code, rec.Code, rec.Body.String())
		}
	}
}

func TestSaveDraftsForwardsRuntimeConflicts(t *testing.T) {
	stub := &draftsStub{}
	if rec := putDrafts(t, stub, partsBody(1)); rec.Code != http.StatusOK || stub.calls != 1 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	stub = &draftsStub{err: &usecase.AIRuntimeHTTPError{StatusCode: 409, Detail: "idempotency_conflict"}}
	if rec := putDrafts(t, stub, partsBody(1)); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "SCRIPT_IDEMPOTENCY_CONFLICT") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func (s *regenStub) GetPartWorkflow(context.Context, string, string, string, string) (map[string]any, error) {
	return nil, nil
}

func TestStaleRevisionFromRuntimeMapsToScriptStaleRevision(t *testing.T) {
	for _, err := range []error{&usecase.AIRuntimeHTTPError{StatusCode: 409, Detail: "stale_revision"}} {
		rec := putDrafts(t, &draftsStub{err: err}, partsBody(1))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "SCRIPT_STALE_REVISION") || !strings.Contains(rec.Body.String(), "stale_revision") {
			t.Fatalf("%v -> %d %s", err, rec.Code, rec.Body.String())
		}
	}
}
