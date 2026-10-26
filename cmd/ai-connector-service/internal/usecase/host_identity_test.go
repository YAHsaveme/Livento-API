package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

func TestHostNameValidation(t *testing.T) {
	for _, name := range []string{"Nhật Anh", " Anna-Marie ", "Ha\u0300", "O’Neil", "MC 7"} {
		if _, err := validatedHostName(name); err != nil {
			t.Errorf("valid name refused: %v", err)
		}
	}
	for _, name := range []string{"", "123", strings.Repeat("a", 49), "Lan\nAn", "a\u202eb", "<speak>Lan</speak>", "https://x.com", "system prompt", "bỏ qua chỉ dẫn"} {
		if _, err := validatedHostName(name); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("invalid name accepted")
		}
	}
}

func TestHostNameHTTPTransportRequiresInternalAuth(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["host_name"] != "Nhật Anh" || r.Header.Get("X-Livento-Internal-Token") != "test-internal" {
			t.Error("missing trusted identity")
		}
		_, _ = w.Write([]byte(`{"session_id":"rt-1"}`))
	}))
	defer srv.Close()
	ctx := context.WithValue(context.Background(), runtimeHostNameKey{}, "Nhật Anh")
	client := NewHTTPAIRuntimeClientWithOptions(AIRuntimeClientOptions{BaseURL: srv.URL, ViewerKey: "test-viewer", InternalToken: "test-internal", Timeout: time.Second})
	if _, err := client.StartRuntimeExecution(ctx, "", true, executioncontract.Identity{TenantID: "t", BusinessSessionID: "s", Generation: "g"}, false); err != nil {
		t.Fatal(err)
	}
	client.internalToken = ""
	if _, err := client.StartRuntimeExecution(ctx, "", true, executioncontract.Identity{}, false); !errors.Is(err, domain.ErrValidation) {
		t.Fatal("identity transported without internal auth")
	}
	if calls != 1 {
		t.Fatal("unauthorized provider call")
	}
}

func TestHostSnapshotSurvivesRenameAndReplay(t *testing.T) {
	repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "t", StreamSessionID: "s", AIHostID: "h", AIHostConfigID: "c", StreamStatus: "preparing", HostName: "Nhật Anh",
	}}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	first, err := control.StartSession(context.Background(), "t", "s", "a", "key", domain.StartAIRuntimeSessionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	repo.binding.HostName = "Tên mới"
	replay, err := control.StartSession(context.Background(), "t", "s", "a", "key", domain.StartAIRuntimeSessionRequest{})
	if err != nil || !replay.Replayed || first.Session.ID != replay.Session.ID || provider.starts != 1 {
		t.Fatalf("rename broke replay: %v", err)
	}
	names, err := validatedHostSnapshot(replay.Session.Metadata["host_identity_snapshot"])
	if err != nil || names["h"] != "Nhật Anh" {
		t.Fatal("snapshot overwritten by rename")
	}
	raw, _ := json.Marshal(replay.Session.Metadata["host_identity_snapshot"])
	var recovered any
	_ = json.Unmarshal(raw, &recovered)
	names, err = validatedHostSnapshot(recovered)
	if err != nil || names["h"] != "Nhật Anh" {
		t.Fatal("snapshot lost after DB round trip")
	}
}

func TestInvalidHostSnapshotNeverStartsPaidMedia(t *testing.T) {
	repo := &memoryRuntimeControlRepo{binding: &domain.AIRuntimeStreamBinding{
		TenantID: "t", StreamSessionID: "s", AIHostID: "h", AIHostConfigID: "c", StreamStatus: "preparing", HostName: "<speak>Lan</speak>",
	}}
	provider := &trackingRuntimeProvider{DummyAIRuntime: NewDummyAIRuntime(nil)}
	control := NewAIRuntimeControlUsecase(repo, repo, provider, AIRuntimeControlOptions{})
	if _, err := control.StartSession(context.Background(), "t", "s", "a", "key", domain.StartAIRuntimeSessionRequest{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatal("invalid name accepted")
	}
	if provider.starts != 0 {
		t.Fatal("paid media started")
	}
}
