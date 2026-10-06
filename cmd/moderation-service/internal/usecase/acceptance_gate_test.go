//go:build acceptance

package usecase

// P0-FB-022-B LOCAL-ONLY driver for the deployments/acceptance harness. It runs the REAL ChatModerationGate (real rule engine,
// real PostgreSQL queue repository) against the harness's disposable loopback database, with the Kafka publisher replaced by an
// in-process capture. It is excluded from every normal build and test run by the `acceptance` build tag.
//
//	ACC_MOD_DSN     loopback postgres URL of the harness database (port 5432 is refused)
//	ACC_MOD_IN      JSON array of raw chat payloads (tenant_id, session_id, platform_message_id, user_id, message, metadata)
//	ACC_MOD_OUT     JSON result file
//	ACC_MOD_ALLOW_ALL=1  mutation: replace the rule engine with an allow-everything evaluator (assertion-strength check)

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livento/livento/cmd/moderation-service/internal/domain"
	"github.com/livento/livento/cmd/moderation-service/internal/repository"
	"github.com/livento/livento/cmd/moderation-service/internal/ruleengine"
	"github.com/livento/livento/pkg/eventbus"
)

type acceptanceOutcome struct {
	EventID       string          `json:"event_id"`
	MessageID     string          `json:"platform_message_id"`
	Status        string          `json:"status"`
	Published     bool            `json:"published"`
	QueueItemID   string          `json:"queue_item_id"`
	ApprovedEvent *eventbus.Event `json:"approved_event,omitempty"`
}

func TestAcceptanceChatGate(t *testing.T) {
	dsn, in, out := os.Getenv("ACC_MOD_DSN"), os.Getenv("ACC_MOD_IN"), os.Getenv("ACC_MOD_OUT")
	if dsn == "" || in == "" || out == "" {
		t.Skip("ACC_MOD_DSN, ACC_MOD_IN and ACC_MOD_OUT are set only by deployments/acceptance")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "" || parsed.Port() == "5432" {
		t.Fatal("acceptance gate driver requires a loopback database on a non-5432 port")
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	var payloads []map[string]any
	if err := json.Unmarshal(raw, &payloads); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	publisher := &recordingChatPublisher{}
	opts := ChatModerationGateOptions{Clock: chatGateClock{now: time.Now().UTC()}}
	if os.Getenv("ACC_MOD_ALLOW_ALL") == "1" {
		opts.RuleEngine = fixedRuleEvaluator{result: ruleengine.Result{
			Version: ruleengine.Version, Action: ruleengine.ActionAllow, Severity: domain.SeverityLow, Passed: true,
		}}
	}
	gate := NewChatModerationGate(repository.NewPostgresQueueRepository(pool), publisher, opts)
	outcomes := []acceptanceOutcome{}
	for _, payload := range payloads {
		id, _ := payload["platform_message_id"].(string)
		tenant, _ := payload["tenant_id"].(string)
		event := eventbus.Event{
			EventID: "acc-" + id, EventType: domain.TopicChatMessageReceived, EventVersion: domain.ChatEventVersion,
			TenantID: tenant, OccurredAt: time.Now().UTC(), Payload: payload,
		}
		before := len(publisher.events)
		result, err := gate.Moderate(ctx, event)
		if err != nil {
			t.Fatalf("Moderate(%s): %v", id, err)
		}
		o := acceptanceOutcome{EventID: event.EventID, MessageID: id, Status: string(result.QueueItem.Status),
			Published: result.Published, QueueItemID: result.QueueItem.ID}
		if len(publisher.events) > before {
			approved := publisher.events[len(publisher.events)-1].event
			o.ApprovedEvent = &approved
		}
		outcomes = append(outcomes, o)
	}
	encoded, _ := json.MarshalIndent(outcomes, "", " ")
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}
