package httpdelivery

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	"github.com/livento/livento/cmd/platform-connector-service/internal/domain"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

const ingestionHandlerTestSecret = "ingestion-handler-test-secret"

func TestChatIngressRejectsMalformedUTF8BeforeJSONDecode(t *testing.T) {
	body := append([]byte(`{"message":"`), 0xff)
	body = append(body, []byte(`"}`)...)
	request := httptest.NewRequest(http.MethodPost, "/chat/messages", bytes.NewReader(body))
	var dst domain.ChatMessageRequest
	if err := decodeIngestionJSON(httptest.NewRecorder(), request, &dst); err == nil {
		t.Fatal("malformed UTF-8 was accepted")
	}
}

type ingestionUsecaseStub struct {
	chatCalled  bool
	mediaCalled bool
	chatErr     error
}

func (s *ingestionUsecaseStub) IngestChatMessage(context.Context, domain.ChatMessageRequest) (*domain.IngestionResult, error) {
	s.chatCalled = true
	if s.chatErr != nil {
		return nil, s.chatErr
	}
	return &domain.IngestionResult{Status: "accepted"}, nil
}

func (s *ingestionUsecaseStub) RequestMediaJob(context.Context, domain.MediaJobRequest) (*domain.IngestionResult, error) {
	s.mediaCalled = true
	return &domain.IngestionResult{Status: "accepted"}, nil
}

func TestIngestionHandlerRequiresJWT(t *testing.T) {
	stub := &ingestionUsecaseStub{}
	router := newIngestionHTTPRouter(stub)
	request := httptest.NewRequest(http.MethodPost, "/chat/messages", strings.NewReader(validChatIngestionBody("tenant-1")))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if stub.chatCalled {
		t.Fatal("chat ingestion was called without authentication")
	}
}

func TestIngestionHandlerRejectsCrossTenantChat(t *testing.T) {
	stub := &ingestionUsecaseStub{}
	router := newIngestionHTTPRouter(stub)
	request := authenticatedIngestionRequest(t, http.MethodPost, "/chat/messages", "tenant-1", validChatIngestionBody("tenant-2"))
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusForbidden, response.Body.String())
	}
	if stub.chatCalled {
		t.Fatal("chat ingestion was called across tenant boundaries")
	}
}

func TestIngestionHandlerAcceptsTenantScopedChat(t *testing.T) {
	stub := &ingestionUsecaseStub{}
	router := newIngestionHTTPRouter(stub)
	request := authenticatedIngestionRequest(t, http.MethodPost, "/chat/messages", "tenant-1", validChatIngestionBody("tenant-1"))
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusAccepted, response.Body.String())
	}
	if !stub.chatCalled {
		t.Fatal("chat ingestion was not called for the authenticated tenant")
	}
}

func TestIngestionHandlerReturnsConflictForExternalMessageContentMismatch(t *testing.T) {
	stub := &ingestionUsecaseStub{
		chatErr: fmt.Errorf("duplicate comment: %w", domain.ErrCommentIdempotencyConflict),
	}
	router := newIngestionHTTPRouter(stub)
	request := authenticatedIngestionRequest(t, http.MethodPost, "/chat/messages", "tenant-1", validChatIngestionBody("tenant-1"))
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusConflict, response.Body.String())
	}
}

func TestIngestionHandlerRejectsCrossTenantMediaJob(t *testing.T) {
	stub := &ingestionUsecaseStub{}
	router := newIngestionHTTPRouter(stub)
	body := `{"tenant_id":"tenant-2","user_id":"user-1","session_id":"session-1","script":"Xin chào"}`
	request := authenticatedIngestionRequest(t, http.MethodPost, "/scripts/media-jobs", "tenant-1", body)
	response := httptest.NewRecorder()

	router.ServeHTTP(response, request)

	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusForbidden, response.Body.String())
	}
	if stub.mediaCalled {
		t.Fatal("media ingestion was called across tenant boundaries")
	}
}

func newIngestionHTTPRouter(stub IngestionUsecase) http.Handler {
	router := chi.NewRouter()
	NewIngestionHandler(router, stub, config.JWTConfig{Secret: ingestionHandlerTestSecret})
	return router
}

func authenticatedIngestionRequest(t *testing.T, method, path, tenantID, body string) *http.Request {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, &middleware.Claims{
		TokenType: "access",
		UserID:    "ingestion-test-user",
		TenantID:  tenantID,
		Role:      "owner",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "ingestion-test-user",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	})
	signed, err := token.SignedString([]byte(ingestionHandlerTestSecret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+signed)
	return request
}

func validChatIngestionBody(tenantID string) string {
	return `{"tenant_id":"` + tenantID + `","session_id":"session-1","platform":"youtube","message":"Giá bao nhiêu?"}`
}
