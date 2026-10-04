package http

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	stdhttp "net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/cmd/ai-connector-service/internal/usecase"
	liventomw "github.com/livento/livento/pkg/middleware"
)

// Test-only compatibility check for P0-FB-017 (Runtime usage evidence). The golden fixture is
// a verbatim copy of the Runtime repository's tests/fixtures/usage_evidence_golden_v1.json: it
// is fed through the REAL HMAC middleware, handler and receiver, with only storage faked.

type usageGolden struct {
	Secret    string `json:"secret"`
	Timestamp string `json:"timestamp"`
	EventID   string `json:"event_id"`
	Body      string `json:"body"`
	Signature string `json:"signature"`
}

func loadUsageGolden(t *testing.T) usageGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/usage_evidence_golden_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var g usageGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// hashStore mimics the Postgres claim: same event_id + same bytes is a duplicate, same
// event_id + different bytes is a conflict.
type hashStore struct {
	mu   sync.Mutex
	seen map[string]string
}

func (s *hashStore) ClaimWebhookEvent(_ context.Context, rec *domain.AIWebhookRecord, _ time.Time) (*domain.AIWebhookClaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]string{}
	}
	prior, ok := s.seen[rec.EventID]
	switch {
	case !ok:
		s.seen[rec.EventID] = rec.PayloadHash
		return &domain.AIWebhookClaim{Record: rec, Acquired: true}, nil
	case prior != rec.PayloadHash:
		return &domain.AIWebhookClaim{Record: rec, Conflict: true}, nil
	default:
		return &domain.AIWebhookClaim{Record: rec, Duplicate: true}, nil
	}
}
func (s *hashStore) StoreAIResponse(context.Context, *domain.AIResponseRecord) error { return nil }
func (s *hashStore) ApplyAIResponseToRequest(context.Context, *domain.AIResponseRecord) error {
	return nil
}
func (s *hashStore) MarkWebhookEventProcessed(context.Context, string, string, time.Time) error {
	return nil
}
func (s *hashStore) MarkWebhookEventFailed(context.Context, string, string, string, time.Time) error {
	return nil
}

type noopJobs struct{}

func (noopJobs) SubmitJob(context.Context, string, string, domain.SubmitJobRequest) (*domain.GenerationJob, error) {
	return nil, nil
}
func (noopJobs) GetJob(context.Context, string, string) (*domain.GenerationJob, error) {
	return nil, nil
}
func (noopJobs) ListJobs(context.Context, domain.ListJobsFilter) ([]*domain.GenerationJob, error) {
	return nil, nil
}
func (noopJobs) HandleAIWebhookEvent(context.Context, domain.AIWebhookEvent) error { return nil }

func usageRouter(secret string, now time.Time) chi.Router {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	clock := func() time.Time { return now }
	receiver := usecase.NewAIWebhookReceiver(noopJobs{}, &hashStore{}, nil, logger, usecase.AIWebhookReceiverOptions{
		Secret: secret, RequireSignature: true, Clock: clock,
	})
	router := chi.NewRouter()
	router.Group(func(r chi.Router) {
		r.Use(liventomw.AIHMACSignature(liventomw.AIHMACSignatureOptions{
			Secret: secret, RequireSignature: true, Clock: clock,
		}))
		NewAIWebhookHandler(receiver, logger).RegisterRoutes(r)
	})
	return router
}

func usageSign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func postUsage(router chi.Router, eventID, timestamp, signature string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(stdhttp.MethodPost, "/webhooks/ai/events", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-AI-Event-Id", eventID)
	req.Header.Set("X-AI-Timestamp", timestamp)
	req.Header.Set("X-AI-Signature", signature)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestUsageEvidenceGoldenFixtureCompatibleWithAIWebhookReceiver(t *testing.T) {
	g := loadUsageGolden(t)
	body := []byte(g.Body)
	secs, err := strconv.ParseInt(g.Timestamp, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(secs, 0).UTC()

	if got := usageSign(g.Secret, g.Timestamp, body); got != g.Signature {
		t.Fatalf("fixture signature is not HMAC-SHA256(secret, ts.body): %s vs %s", got, g.Signature)
	}

	t.Run("accepts the Runtime-signed fixture with 202 and a duplicate resend with 202", func(t *testing.T) {
		router := usageRouter(g.Secret, now)
		first := postUsage(router, g.EventID, g.Timestamp, g.Signature, body)
		if first.Code != stdhttp.StatusAccepted {
			t.Fatalf("want 202, got %d: %s", first.Code, first.Body.String())
		}
		again := postUsage(router, g.EventID, g.Timestamp, g.Signature, body)
		if again.Code != stdhttp.StatusAccepted || !strings.Contains(again.Body.String(), `"duplicate":true`) {
			t.Fatalf("want duplicate 202, got %d: %s", again.Code, again.Body.String())
		}
	})

	t.Run("same event_id with different bytes is 409", func(t *testing.T) {
		router := usageRouter(g.Secret, now)
		if rec := postUsage(router, g.EventID, g.Timestamp, g.Signature, body); rec.Code != stdhttp.StatusAccepted {
			t.Fatalf("seed: got %d", rec.Code)
		}
		changed := []byte(strings.Replace(g.Body, `"usage_sequence":3`, `"usage_sequence":4`, 1))
		if string(changed) == g.Body {
			t.Fatal("fixture no longer contains usage_sequence 3; update the test")
		}
		rec := postUsage(router, g.EventID, g.Timestamp, usageSign(g.Secret, g.Timestamp, changed), changed)
		if rec.Code != stdhttp.StatusConflict {
			t.Fatalf("want 409, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("wrong signature is 401", func(t *testing.T) {
		router := usageRouter(g.Secret, now)
		bad := usageSign("another-secret", g.Timestamp, body)
		if rec := postUsage(router, g.EventID, g.Timestamp, bad, body); rec.Code != stdhttp.StatusUnauthorized {
			t.Fatalf("want 401, got %d", rec.Code)
		}
	})

	t.Run("correctly signed but skewed timestamp is 401", func(t *testing.T) {
		router := usageRouter(g.Secret, now.Add(10*time.Minute))
		if rec := postUsage(router, g.EventID, g.Timestamp, g.Signature, body); rec.Code != stdhttp.StatusUnauthorized {
			t.Fatalf("want 401, got %d", rec.Code)
		}
	})
}
