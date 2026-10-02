package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
	"github.com/livento/livento/pkg/executioncontract"
)

// mediaProvider is a DOUBLE of the Runtime: it applies evidence with the real
// executioncontract reducer, so sequence/generation/correlation rules are the
// production ones. No network is involved.
type mediaProvider struct {
	*autonomousProvider
	opening      *OpeningMedia
	applied      []executioncontract.Evidence
	staleOnce    int
	rejectAlways string
}

func (p *mediaProvider) GetExecutionWithOpening(context.Context, string) (executioncontract.State, *OpeningMedia, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state, p.opening, nil
}

func (p *mediaProvider) SubmitExecutionEvidence(_ context.Context, _ string, e executioncontract.Evidence) (executioncontract.State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.staleOnce > 0 {
		p.staleOnce--
		return executioncontract.State{}, &AIRuntimeHTTPError{StatusCode: http.StatusConflict, Detail: `{"code":"stale_sequence"}`}
	}
	if p.rejectAlways != "" {
		return executioncontract.State{}, &AIRuntimeHTTPError{StatusCode: http.StatusConflict, Detail: `{"code":"` + p.rejectAlways + `"}`}
	}
	next, err := executioncontract.Apply(p.state, e)
	if err != nil {
		code, _, _ := cutCode(err.Error())
		return executioncontract.State{}, &AIRuntimeHTTPError{StatusCode: http.StatusConflict, Detail: `{"code":"` + code + `"}`}
	}
	p.state = next
	p.applied = append(p.applied, e)
	return next, nil
}

func cutCode(s string) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func mediaFixture() (*aiRuntimeControlUsecase, *mediaProvider, *memoryRuntimeControlRepo, executioncontract.Identity) {
	control, base, id := autonomousFixture()
	base.state = executioncontract.State{Identity: id, Phase: executioncontract.Preparing, Sequence: 3}
	repo := control.sessions.(*memoryRuntimeControlRepo)
	provider := &mediaProvider{autonomousProvider: base}
	control.provider = provider
	return control, provider, repo, id
}

func readyInput(id executioncontract.Identity) MediaEvidenceInput {
	return MediaEvidenceInput{Kind: executioncontract.RuntimeReady, ExpectedGeneration: id.Generation, ReadinessID: "mr:1",
		DestinationID: "dest-1", SourceID: "lk:room/avatar/v+a", EgressID: "EG_1", MediaReady: true, PlatformReady: true}
}

func TestSubmitRuntimeReadyAppliesWithFreshSequenceAndRecordsD6(t *testing.T) {
	control, provider, repo, id := mediaFixture()
	result, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, readyInput(id))
	if err != nil || result.Status != "applied" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	e := provider.applied[0]
	if e.Sequence != 4 || e.Kind != executioncontract.RuntimeReady || e.Phase != executioncontract.Ready || e.Identity != id || !e.MediaReadiness.Ready() {
		t.Fatalf("evidence = %+v", e)
	}
	media, _ := repo.session.Metadata[executioncontract.MediaReadinessKey].(map[string]any)
	if media["generation"] != id.Generation || media["runtime_session_id"] != id.RuntimeSessionID || media["readiness_id"] != "mr:1" ||
		media["destination_id"] != "dest-1" || media["egress_id"] != "EG_1" || media["source_id"] == "" || media["recorded_at"] == "" {
		t.Fatalf("D6 = %v", media)
	}
	firstRecorded := media["recorded_at"]

	// Replay: no second Runtime write, D6 re-recorded with its original time.
	replay, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, readyInput(id))
	if err != nil || replay.Status != "replayed" || len(provider.applied) != 1 {
		t.Fatalf("replay=%+v err=%v applied=%d", replay, err, len(provider.applied))
	}
	if again := repo.session.Metadata[executioncontract.MediaReadinessKey].(map[string]any); again["recorded_at"] != firstRecorded {
		t.Fatal("replay rewrote recorded_at")
	}
}

func TestSubmitRuntimeReadyRejectsStaleGenerationBadKindAndNotReady(t *testing.T) {
	control, provider, repo, id := mediaFixture()
	var rejected *MediaEvidenceError

	in := readyInput(id)
	in.ExpectedGeneration = "old-generation"
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); !errors.As(err, &rejected) || rejected.Code != "stale_generation" {
		t.Fatalf("stale generation err = %v", err)
	}
	in = readyInput(id)
	in.Kind = executioncontract.Health
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("health evidence err = %v", err)
	}
	in = readyInput(id)
	in.PlatformReady = false
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); !errors.As(err, &rejected) {
		t.Fatalf("not ready err = %v", err)
	}
	in = readyInput(id)
	in.DestinationID = ""
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("missing destination err = %v", err)
	}
	if len(provider.applied) != 0 || repo.session.Metadata[executioncontract.MediaReadinessKey] != nil {
		t.Fatal("rejected evidence had an effect")
	}
	// A superseded runtime state never records D6 for the new generation.
	provider.state.Generation = "runtime-moved-on"
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, readyInput(id)); !errors.As(err, &rejected) || rejected.Code != "stale_generation" {
		t.Fatalf("runtime generation err = %v", err)
	}
	if repo.session.Metadata[executioncontract.MediaReadinessKey] != nil {
		t.Fatal("D6 recorded for a stale generation")
	}
}

func TestSubmitEvidenceRetriesOnceOnStaleSequenceThenFailsTyped(t *testing.T) {
	control, provider, _, id := mediaFixture()
	provider.staleOnce = 1
	if r, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, readyInput(id)); err != nil || r.Status != "applied" || len(provider.applied) != 1 {
		t.Fatalf("one race: %+v %v applied=%d", r, err, len(provider.applied))
	}
	control2, provider2, repo2, id2 := mediaFixture()
	provider2.staleOnce = 2
	var rejected *MediaEvidenceError
	if _, err := control2.SubmitMediaEvidence(context.Background(), id2.TenantID, id2.BusinessSessionID, readyInput(id2)); !errors.As(err, &rejected) || rejected.Code != "stale_sequence" {
		t.Fatalf("second race err = %v", err)
	}
	if len(provider2.applied) != 0 || repo2.session.Metadata[executioncontract.MediaReadinessKey] != nil {
		t.Fatal("duplicate or partial apply")
	}
}

func startedFixture() (*aiRuntimeControlUsecase, *mediaProvider, executioncontract.Identity, MediaEvidenceInput) {
	control, provider, _, id := mediaFixture()
	in := readyInput(id)
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); err != nil {
		panic(err)
	}
	provider.state.StartCommandID, provider.state.OpeningTurnID = executioncontract.StartCommandID(id), "turn-1"
	provider.state.Phase = executioncontract.Warming
	first := in
	first.Kind, first.OpeningTurnID, first.MediaUtteranceID, first.MediaEvidenceID = executioncontract.FirstAIBroadcast, "turn-1", "utt-1", "me:1"
	return control, provider, id, first
}

func TestSubmitFirstBroadcastIsCorrelatedAndOneShot(t *testing.T) {
	control, provider, id, first := startedFixture()
	if r, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, first); err != nil || r.Status != "applied" || !provider.state.FirstBroadcast {
		t.Fatalf("result=%+v err=%v", r, err)
	}
	last := provider.applied[len(provider.applied)-1]
	if last.Kind != executioncontract.FirstAIBroadcast || last.MediaEvidenceID != "me:1" || last.Phase != executioncontract.Warming {
		t.Fatalf("evidence = %+v", last)
	}
	var rejected *MediaEvidenceError
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, first); !errors.As(err, &rejected) || rejected.Code != "already_live" {
		t.Fatalf("second apply err = %v", err)
	}
}

func TestSubmitFirstBroadcastUncorrelatedIsNeverSent(t *testing.T) {
	for name, mutate := range map[string]func(*MediaEvidenceInput){
		"wrong opening turn":  func(in *MediaEvidenceInput) { in.OpeningTurnID = "turn-9" },
		"readiness mismatch":  func(in *MediaEvidenceInput) { in.ReadinessID = "mr:other" },
		"source mismatch":     func(in *MediaEvidenceInput) { in.SourceID = "lk:other" },
		"missing utterance":   func(in *MediaEvidenceInput) { in.MediaUtteranceID = "" },
		"missing evidence id": func(in *MediaEvidenceInput) { in.MediaEvidenceID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			control, provider, id, first := startedFixture()
			before := len(provider.applied)
			mutate(&first)
			var rejected *MediaEvidenceError
			if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, first); !errors.As(err, &rejected) || rejected.Code != "uncorrelated_media" {
				t.Fatalf("err = %v", err)
			}
			if len(provider.applied) != before || provider.state.FirstBroadcast {
				t.Fatal("uncorrelated evidence reached the Runtime")
			}
		})
	}
}

func TestSubmitFirstBroadcastBeforeStartIsUncorrelated(t *testing.T) {
	control, provider, _, id := mediaFixture()
	in := readyInput(id)
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); err != nil {
		t.Fatal(err)
	}
	in.Kind, in.OpeningTurnID, in.MediaUtteranceID, in.MediaEvidenceID = executioncontract.FirstAIBroadcast, "turn-1", "utt-1", "me:1"
	var rejected *MediaEvidenceError
	if _, err := control.SubmitMediaEvidence(context.Background(), id.TenantID, id.BusinessSessionID, in); !errors.As(err, &rejected) || rejected.Code != "uncorrelated_media" || provider.state.FirstBroadcast {
		t.Fatalf("err = %v", err)
	}
}

func TestGetMediaExecutionRelaysOpeningAndRejectsStaleIdentity(t *testing.T) {
	control, provider, _, id := mediaFixture()
	at := time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)
	provider.opening = &OpeningMedia{OpeningTurnID: "turn-1", MediaUtteranceID: "utt-1", PlaybackStartedAt: &at}
	got, err := control.GetMediaExecution(context.Background(), id.TenantID, id.BusinessSessionID)
	if err != nil || got.Opening == nil || !got.Opening.PlaybackStartedAt.Equal(at) {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	provider.state.Generation = "other"
	var rejected *MediaEvidenceError
	if _, err := control.GetMediaExecution(context.Background(), id.TenantID, id.BusinessSessionID); !errors.As(err, &rejected) {
		t.Fatalf("stale err = %v", err)
	}
}

func TestRuntimeOpeningMediaDecodesAdditiveField(t *testing.T) {
	var body struct {
		State        executioncontract.State `json:"state"`
		OpeningMedia *OpeningMedia           `json:"opening_media"`
	}
	raw := `{"state":{"tenant_id":"t","phase":"ready","unknown_new_field":1},"opening_media":{"opening_turn_id":"a","media_utterance_id":"b","approved_envelope_hash":"h","playback_started_at":null}}`
	if err := json.Unmarshal([]byte(raw), &body); err != nil || body.OpeningMedia == nil || body.OpeningMedia.PlaybackStartedAt != nil {
		t.Fatalf("decode: %+v %v", body, err)
	}
}

// FLAG-010-3: the only RequestAutonomousStart hunk.
func TestAutonomousStartForFacebookP0RequiresLiveOnlyWhenEnabled(t *testing.T) {
	for _, tc := range []struct {
		name     string
		enabled  bool
		platform string
		mode     string
		status   string
		wantErr  bool
	}{
		{"facebook ready, enabled", true, "facebook", "merchant_preparation_required", "ready", true},
		{"facebook preparing, enabled", true, "facebook", "merchant_preparation_required", "preparing", true},
		{"facebook live, enabled", true, "facebook", "merchant_preparation_required", "live", false},
		{"facebook ready, flag off", false, "facebook", "merchant_preparation_required", "ready", false},
		{"facebook legacy", true, "facebook", "legacy", "ready", false},
		{"tiktok ready", true, "tiktok", "merchant_preparation_required", "ready", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control, _, id := autonomousFixture()
			control.requireLiveFacebook = tc.enabled
			control.sessions.(*memoryRuntimeControlRepo).binding = &domain.AIRuntimeStreamBinding{
				TenantID: id.TenantID, StreamSessionID: id.BusinessSessionID, Platform: tc.platform, CatalogPreparationMode: tc.mode, StreamStatus: tc.status}
			_, _, err := control.RequestAutonomousStart(context.Background(), id.TenantID, id.BusinessSessionID, "owner", id)
			if (err != nil) != tc.wantErr || (tc.wantErr && !errors.Is(err, domain.ErrAIRuntimeInvalidTransition)) {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

// F1 / C-MEDIA-001: testdata/opening_media_playback_started.json is byte-identical to the
// Runtime repo fixture tests/fixtures/opening_media_playback_started.json (the Runtime test
// asserts its GET /execution emits exactly this object). Decoded here through the real HTTP client.
func TestRuntimeExecutionOpeningMediaSharedFixtureDecodesThroughHTTPClient(t *testing.T) {
	fixture, err := os.ReadFile("testdata/opening_media_playback_started.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":{},"capabilities":{},"opening_media":` + string(fixture) + `}`))
	}))
	defer srv.Close()
	client := NewHTTPAIRuntimeClient(srv.URL, "k", time.Second, nil)
	_, opening, err := client.GetExecutionWithOpening(context.Background(), "rt-1")
	if err != nil {
		t.Fatalf("Runtime opening_media rejected: %v", err)
	}
	want := time.Date(2025, 9, 30, 10, 0, 0, 250000000, time.UTC)
	if opening == nil || opening.PlaybackStartedAt == nil || !opening.PlaybackStartedAt.Equal(want) {
		t.Fatalf("playback_started_at = %+v, want %s", opening, want)
	}
}

// The decoder stays strict: only an RFC3339 string (or null) is accepted; an epoch number is a contract violation.
func TestRuntimeOpeningMediaRejectsEpochNumber(t *testing.T) {
	var opening OpeningMedia
	if err := json.Unmarshal([]byte(`{"playback_started_at":1759226400.25}`), &opening); err == nil {
		t.Fatal("epoch float must not decode")
	}
}
