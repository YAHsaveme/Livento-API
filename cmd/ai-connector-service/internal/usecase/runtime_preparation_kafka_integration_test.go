package usecase

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/eventbus"
)

// FIND-1 broker-level integration. Adds to the service-level suite a real
// Kafka broker: stream-service's own Owner API publishes lifecycle events, and
// the production eventbus.Consumer (retry, commit) delivers them to the
// candidate handler. The Python Runtime and media stay substituted.
//
// Requires a fresh broker, and a stream-service started with a short
// STREAM_PREPARATION_TIMEOUT and Kafka publishing enabled.
func TestFIND1KafkaLifecycleThroughRealBroker(t *testing.T) {
	brokers, jwtSecret := os.Getenv("LIVENTO_FIND1_KAFKA_BROKERS"), os.Getenv("LIVENTO_FIND1_STREAM_JWT_SECRET")
	if brokers == "" || jwtSecret == "" {
		t.Skip("set LIVENTO_FIND1_KAFKA_BROKERS and LIVENTO_FIND1_STREAM_JWT_SECRET for the FIND-1 broker suite")
	}
	e := newServiceEnv(t)
	kafkaCfg := config.LoadKafkaConfig()
	kafkaCfg.Brokers = strings.Split(brokers, ",")
	kafkaCfg.GroupID = "find1-" + uuid.NewString()
	kafkaCfg.ConsumerInitialBackoff = 100 * time.Millisecond
	kafkaCfg.ConsumerMaxBackoff = time.Second
	kafkaCfg.ConsumerMaxAttempts = 20
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	topics := []string{TopicStreamPrepareRequested, TopicStreamFailed, TopicStreamCanceled}
	// One group with a reader per topic, as main.go wires it. A fresh group
	// rebalances several times before it fetches, so each consumer must see a
	// warm-up marker (ignored by the handler) before any session starts.
	warm := make(chan string, len(topics))
	for _, topic := range topics {
		consumer := eventbus.NewConsumer(kafkaCfg, topic, func(ctx context.Context, event eventbus.Event) error {
			if event.EventType == "find1.warmup" {
				warm <- topic
			}
			return e.consumer.Handle(ctx, event)
		}, logger)
		go func() { _ = consumer.Start(t.Context()) }()
		t.Cleanup(func() { _ = consumer.Close() })
	}
	producer := eventbus.NewProducer(kafkaCfg, logger)
	t.Cleanup(func() { _ = producer.Close() })
	for _, topic := range topics {
		if err := producer.Publish(t.Context(), topic, eventbus.NewEvent("find1.warmup", "1.0", e.tenant, map[string]any{})); err != nil {
			t.Fatal(err)
		}
	}
	for seen := map[string]bool{}; len(seen) < len(topics); {
		select {
		case topic := <-warm:
			seen[topic] = true
		case <-time.After(3 * time.Minute):
			t.Fatalf("consumer group never received warm-up markers: %v", seen)
		}
	}

	owner := uuid.NewString()
	e.exec(`INSERT INTO users (id, email, password_hash) VALUES ($1, $2, 'test')`, owner, owner+"@find1.test")
	token := hs256(t, jwtSecret, map[string]any{
		"iss": "livento-auth", "aud": "livento-api", "token_type": "access", "user_id": owner, "tenant_ids": []string{e.tenant},
		"tenant_roles": map[string]string{e.tenant: "owner"}, "exp": time.Now().Add(time.Hour).Unix(),
	})
	api := func(path string, body any) (int, map[string]any) {
		encoded, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, os.Getenv("LIVENTO_FIND1_STREAM_SERVICE_URL")+"/api/v1/workspaces/"+e.tenant+"/streams"+path, bytes.NewReader(encoded))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&envelope)
		return resp.StatusCode, envelope.Data
	}
	start := func() string {
		status, created := api("/", map[string]any{
			"ai_host_id": e.host, "ai_host_config_id": e.config, "title": "FIND-1 broker", "platform_account_id": "account-1",
			"scheduled_start_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
			"scheduled_end_at":   time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
		})
		id, _ := created["id"].(string)
		if status != http.StatusCreated || id == "" {
			t.Fatalf("create stream = %d %v", status, created)
		}
		if status, started := api("/"+id+"/start", map[string]any{}); status != http.StatusAccepted || started["status"] != "preparing" {
			t.Fatalf("start stream = %d %v", status, started)
		}
		return id
	}
	waitFor := func(what string, done func() bool) {
		t.Helper()
		deadline := time.Now().Add(45 * time.Second)
		for !done() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	runtimeActive := func(id string) func() bool {
		return func() bool { count, status := e.runtimeRows(id); return count == 1 && status == "active" }
	}

	// Two P0 sessions start through the real broker; neither fails.
	bound, unbound := start(), start()
	waitFor("bound-session runtime", runtimeActive(bound))
	waitFor("unbound-session runtime", runtimeActive(unbound))
	for _, id := range []string{bound, unbound} {
		if status, _ := e.streamStatus(id); status != "preparing" {
			t.Fatalf("P0 stream %s = %s before binding, want preparing", id, status)
		}
	}
	// Owner/Admin cannot force the unbound session READY.
	if status, _ := api("/"+unbound+"/ready", map[string]any{}); status != http.StatusConflict {
		t.Fatalf("Owner /ready on unbound P0 = %d, want 409", status)
	}

	if err := e.bind(bound); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if status, _ := e.streamStatus(bound); status != "ready" {
		t.Fatalf("bound stream = %s, want ready", status)
	}

	// A redelivered and a late prepare event travel through the broker too.
	for _, id := range []string{"redelivered-" + bound, "late-" + bound} {
		event := eventbus.NewEvent(TopicStreamPrepareRequested, "1.0", e.tenant, map[string]any{})
		event.EventID, event.SessionID = id, bound
		if err := producer.Publish(t.Context(), TopicStreamPrepareRequested, event); err != nil {
			t.Fatal(err)
		}
	}

	// The unbound session times out in stream-service; its failed event
	// reaches the consumer through the broker and stops the runtime.
	waitFor("unbound preparation timeout", func() bool { status, _ := e.streamStatus(unbound); return status == "failed" })
	if _, reason := e.streamStatus(unbound); reason != "preparation_timeout" {
		t.Fatalf("unbound failure reason = %q", reason)
	}
	waitFor("timed-out runtime cleanup", func() bool { _, status := e.runtimeRows(unbound); return status == "stopped" })

	time.Sleep(2 * time.Second) // let the late events drain
	if starts, _ := e.runtime.counts(); starts != 2 {
		t.Fatalf("provider starts = %d, want exactly one per session", starts)
	}
	if status, _ := e.streamStatus(bound); status != "ready" {
		t.Fatalf("bound stream after late events = %s", status)
	}
	if status, live := api("/"+bound+"/go-live", map[string]any{}); status != http.StatusOK || live["status"] != "live" {
		t.Fatalf("READY -> live = %d %v", status, live)
	}
	var runtimeCount int
	if err := e.db.QueryRow(t.Context(), `SELECT count(*) FROM ai_runtime_sessions WHERE tenant_id = $1`, e.tenant).Scan(&runtimeCount); err != nil || runtimeCount != 2 {
		t.Fatalf("runtime rows for tenant = %d %v", runtimeCount, err)
	}
}

// hs256 signs a JWT with the standard library, matching pkg/middleware claims.
func hs256(t *testing.T, secret string, claims map[string]any) string {
	t.Helper()
	encode := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	unsigned := encode(map[string]string{"alg": "HS256", "typ": "JWT"}) + "." + encode(claims)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(unsigned))
	return fmt.Sprintf("%s.%s", unsigned, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
}
