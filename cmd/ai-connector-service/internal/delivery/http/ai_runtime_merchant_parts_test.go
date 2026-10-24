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
	return `{"drafts":[{"product_id":"p","expected_version_id":"version:00112233aabb","parts":[` + strings.Join(parts, ",") + `]}]}`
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
	body := `{"drafts":[{"product_id":"p","expected_version_id":"version:00112233aabb","parts":[{"display_text":"x"}]},{"product_id":"q","display_text":"y"}]}`
	if rec := putDrafts(t, stub, body); rec.Code != http.StatusBadRequest || stub.calls != 0 {
		t.Fatalf("%d calls=%d", rec.Code, stub.calls)
	}
}

func TestSaveDraftsRejectsClientSource(t *testing.T) {
	stub := &draftsStub{}
	body := `{"drafts":[{"product_id":"p","expected_version_id":"version:00112233aabb","parts":[{"display_text":"x","source":"llm"}]}]}`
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
