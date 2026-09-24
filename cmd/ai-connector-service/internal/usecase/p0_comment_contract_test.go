package usecase

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/eventbus"
)

type p0BindingResolver struct {
	binding *domain.AIRuntimeStreamBinding
}

func (r p0BindingResolver) GetStreamBinding(context.Context, string, string) (*domain.AIRuntimeStreamBinding, error) {
	return r.binding, nil
}

func p0ApprovedEvent(text string, metadata map[string]any) eventbus.Event {
	sourceTime := time.Date(2026, 9, 24, 2, 0, 0, 123456789, time.UTC)
	return eventbus.Event{
		EventID: "approved-1", EventType: domain.TopicChatMessageApproved,
		TenantID: "tenant-1", SessionID: "business-1",
		Payload: domain.NormalizedChatMessage{
			TenantID: "tenant-1", SessionID: "business-1", Platform: "facebook",
			PlatformMessageID: "message-1", MessageID: "message-1",
			UserID: "viewer-1", Message: text, ReceivedAt: sourceTime,
			Metadata: metadata,
		},
	}
}

func TestP0ApprovedCommentBoundAndProvenance(t *testing.T) {
	metadata := map[string]any{
		"ai_session_id": "runtime-1", "platform_account_id": "page-1",
		"external_session_id": "live-1",
		"moderation":          map[string]any{"status": "approved", "queue_item_id": "queue-1"},
	}
	binding := &domain.AIRuntimeStreamBinding{
		TenantID: "tenant-1", StreamSessionID: "business-1", Platform: "facebook",
		ConnectedAccountID: "page-1", ExternalSessionID: "live-1",
	}
	for _, text := range []string{"a", strings.Repeat("a", 499), strings.Repeat("a", 500), strings.Repeat("a", 501), strings.Repeat("a", 999), strings.Repeat("a", 1000), strings.Repeat("ắ", 1000), strings.Repeat("😀", 1000), strings.Repeat("a\u0301", 500), "a  b"} {
		runtime := &fakeLiveInputRuntime{}
		uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{StreamBindingResolver: p0BindingResolver{binding}})
		result, err := uc.HandleChatEvent(context.Background(), p0ApprovedEvent(text, metadata))
		if err != nil || result.Status != "accepted" || runtime.calls != 1 {
			t.Fatalf("text length %d: result=%#v err=%v calls=%d", len([]rune(text)), result, err, runtime.calls)
		}
		req := runtime.req
		if req.Input.Message != text || req.ContractVersion != "p0.v1" || req.TenantID != "tenant-1" ||
			req.BusinessSessionID != "business-1" || req.Input.Platform != "facebook" ||
			req.ConnectedAccountID != "page-1" || req.ExternalSessionID != "live-1" ||
			req.SourceMessageID != "message-1" || req.Input.UserID != "viewer-1" ||
			req.ModerationRef != "queue-1" || !req.Input.ReceivedAt.Equal(time.Date(2026, 9, 24, 2, 0, 0, 123456789, time.UTC)) {
			t.Fatalf("P0 provenance/text lost: %#v", req)
		}
	}
	for _, text := range []string{"", "   ", strings.Repeat("a", 1001), strings.Repeat("ắ", 1001), strings.Repeat("😀", 1001), strings.Repeat("a\u0301", 500) + "a"} {
		runtime := &fakeLiveInputRuntime{}
		uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{StreamBindingResolver: p0BindingResolver{binding}})
		result, err := uc.HandleChatEvent(context.Background(), p0ApprovedEvent(text, metadata))
		if err != nil || result.Status != "skipped" || runtime.calls != 0 {
			t.Fatalf("invalid length %d delivered: result=%#v err=%v", len([]rune(text)), result, err)
		}
	}
	for _, field := range []string{"platform_account_id", "external_session_id"} {
		bad := map[string]any{}
		for k, v := range metadata {
			bad[k] = v
		}
		bad[field] = "wrong"
		runtime := &fakeLiveInputRuntime{}
		uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{StreamBindingResolver: p0BindingResolver{binding}})
		result, err := uc.HandleChatEvent(context.Background(), p0ApprovedEvent("hello", bad))
		if err != nil || result.Reason != "p0_provenance_missing_or_mismatched" || runtime.calls != 0 {
			t.Fatalf("wrong %s delivered: result=%#v err=%v", field, result, err)
		}
	}
	for _, flag := range []string{"source_timestamp_generated", "source_message_id_generated"} {
		bad := map[string]any{}
		for k, v := range metadata {
			bad[k] = v
		}
		bad[flag] = true
		runtime := &fakeLiveInputRuntime{}
		uc := NewLiveChatInputUsecase(runtime, nil, LiveChatInputOptions{StreamBindingResolver: p0BindingResolver{binding}})
		result, err := uc.HandleChatEvent(context.Background(), p0ApprovedEvent("hello", bad))
		if err != nil || result.Reason != "p0_provenance_missing_or_mismatched" || runtime.calls != 0 {
			t.Fatalf("generated %s delivered: result=%#v err=%v", flag, result, err)
		}
	}
}
