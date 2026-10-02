package httpdelivery

import (
	"context"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/stream-service/internal/domain"
)

// P0-FB-015 F2 (NO_AI_PATH): simulator output goes only to the realtime/UI SSE
// broker. It must not import the event bus or name the raw or approved chat
// topics, so it cannot reach moderation, the approved topic or AI input.
func TestChatSimulatorHasNoPathToTheApprovedTopicOrAIInput(t *testing.T) {
	files := []string{
		"chat_simulator_handler.go",
		filepath.Join("..", "..", "usecase", "chat_simulator.go"),
	}
	fset := token.NewFileSet()
	for _, file := range files {
		parsed, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.HasSuffix(path, "/pkg/eventbus") || strings.Contains(path, "kafka") {
				t.Fatalf("%s imports %s: simulator output must stay on SSE", file, path)
			}
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, topic := range []string{"livestream.chat.message.approved", "livestream.chat.message.received", "TopicChatMessageApproved", "ai-runtime"} {
			if strings.Contains(string(source), topic) {
				t.Fatalf("%s references %q", file, topic)
			}
		}
	}
}

// The only sink of the simulator publisher is the SSE broker of the same session.
func TestChatSimulatorPublisherOnlyFeedsTheSessionSSEBroker(t *testing.T) {
	broker := NewSSEBroker(nil)
	events, _ := broker.Subscribe("tenant-1", "session-1", "")
	other, _ := broker.Subscribe("tenant-1", "session-2", "")
	err := NewSSEChatEventPublisher(broker).PublishChatEvent(context.Background(), &domain.SimulatedChatMessage{TenantID: "tenant-1", SessionID: "session-1"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
	case <-time.After(time.Second):
		t.Fatal("same-session subscriber did not receive the simulated event")
	}
	select {
	case <-other:
		t.Fatal("another session received the simulated event")
	default:
	}
}
