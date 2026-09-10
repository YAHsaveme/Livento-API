package response

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/livento/livento/pkg/middleware"
)

func TestJSONResponse(t *testing.T) {
	var body APIResponse
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	middleware.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		JSON(w, r, http.StatusCreated, map[string]string{"id": "item-1"})
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusCreated)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("content type = %q, want application/json", got)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !body.Success {
		t.Fatal("success = false, want true")
	}
	if body.RequestID == "" {
		t.Fatal("request id should be included")
	}
	if body.Data == nil {
		t.Fatal("data should be included")
	}
}

func TestErrorResponse(t *testing.T) {
	var body APIResponse
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-ID", "request-1")
	rec := httptest.NewRecorder()

	middleware.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Error(w, r, http.StatusBadRequest, "bad_request", "invalid input")
	})).ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Success {
		t.Fatal("success = true, want false")
	}
	if body.Error == nil || body.Error.Code != "bad_request" || body.Error.Message != "invalid input" {
		t.Fatalf("error = %#v", body.Error)
	}
	if body.RequestID != "request-1" {
		t.Fatalf("request id = %q, want request-1", body.RequestID)
	}
}
