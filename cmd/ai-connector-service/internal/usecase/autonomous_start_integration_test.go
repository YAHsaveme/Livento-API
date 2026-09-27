package usecase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// Lose one response after the real Runtime accepted it. Retrying must query the
// same semantic command, never dispatch a second approved opening.
type lostStartResponse struct {
	mu   sync.Mutex
	lost bool
}

func (x *lostStartResponse) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return response, err
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if req.Method == http.MethodPost && !x.lost {
		x.lost = true
		response.Body.Close()
		return nil, errors.New("fixture: response lost after consumer handled start")
	}
	return response, nil
}

func TestAutonomousStartRealRuntimeIntegration(t *testing.T) {
	base := os.Getenv("P0_FB_007_RUNTIME_URL")
	if base == "" {
		t.Skip("start tests/fixtures/autonomous_start_server.py and set P0_FB_007_RUNTIME_URL for controlled cross-repo HTTP integration")
	}
	type fixtureState struct {
		Identity executioncontract.Identity `json:"identity"`
		Media    struct {
			OpeningTurnID string `json:"opening_turn_id"`
			UtteranceID   string `json:"media_utterance_id"`
		} `json:"media"`
		OpeningCount int `json:"opening_count"`
	}
	readFixture := func() fixtureState {
		t.Helper()
		resp, err := http.Get(base + "/fixture")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var f fixtureState
		if err = json.NewDecoder(resp.Body).Decode(&f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	fixture := readFixture()
	id := fixture.Identity
	repo := &memoryRuntimeControlRepo{session: &domain.AIRuntimeSession{TenantID: id.TenantID, StreamSessionID: id.BusinessSessionID, RuntimeSessionID: id.RuntimeSessionID, Status: domain.AIRuntimeSessionStatusActive, CreatedAt: time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC), Metadata: map[string]any{"execution_contract": executioncontract.Version, "execution_generation": id.Generation}}}
	client := NewHTTPAIRuntimeClient(base, "", 5*time.Second, nil)
	client.httpClient.Transport = &lostStartResponse{}
	control := NewAIRuntimeControlUsecase(repo, repo, client, AIRuntimeControlOptions{}).(*aiRuntimeControlUsecase)
	ctx := context.Background()
	if _, _, err := control.RequestAutonomousStart(ctx, id.TenantID, id.BusinessSessionID, "owner", id); err == nil {
		t.Fatal("expected lost transport response")
	}
	outcome, replayed, err := control.RequestAutonomousStart(ctx, id.TenantID, id.BusinessSessionID, "owner", id)
	if err != nil || !replayed || outcome.Status != "applied" || outcome.CommandID != executioncontract.StartCommandID(id) {
		t.Fatalf("retry disagreement: %+v %v %v", outcome, replayed, err)
	}
	state, _, err := control.GetExecution(ctx, id.TenantID, id.BusinessSessionID)
	if err != nil || state.FirstBroadcast || state.Phase != executioncontract.Ready {
		t.Fatalf("scheduling became live: %+v %v", state, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for fixture.Media.UtteranceID == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		fixture = readFixture()
	}
	if fixture.Media.UtteranceID == "" || fixture.OpeningCount != 1 {
		t.Fatalf("missing/split opening: %+v", fixture)
	}
	evidence := executioncontract.Evidence{Identity: id, Sequence: 2, Kind: executioncontract.FirstAIBroadcast, Phase: executioncontract.Warming, OccurredAt: time.Now().UTC(), MediaReadiness: state.MediaReadiness, OpeningTurnID: fixture.Media.OpeningTurnID, MediaUtteranceID: fixture.Media.UtteranceID, MediaEvidenceID: "go-python-playback-fixture"}
	body, _ := json.Marshal(evidence)
	sendEvidence := func() int {
		t.Helper()
		resp, err := http.Post(base+"/api/v1/sessions/"+id.RuntimeSessionID+"/execution/evidence", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if status := sendEvidence(); status != 200 {
		t.Fatalf("correlated media rejected: %d", status)
	}
	if status := sendEvidence(); status != 409 {
		t.Fatalf("duplicate media accepted: %d", status)
	}
	state, _, err = control.GetExecution(ctx, id.TenantID, id.BusinessSessionID)
	if err != nil || !state.FirstBroadcast || state.FirstPlayableEvidenceID != evidence.MediaEvidenceID {
		t.Fatalf("media disagreement: %+v %v", state, err)
	}
	if readFixture().OpeningCount != 1 {
		t.Fatal("duplicate opening after retry/evidence")
	}
}
