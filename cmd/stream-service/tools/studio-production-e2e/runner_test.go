package main

import (
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"
)

type fakeProbeAPI struct {
	cast          []castMemberInput
	sources       []mediaSource
	calls         []string
	status        string
	egressStopped bool
}

func (f *fakeProbeAPI) Health(context.Context) error {
	f.calls = append(f.calls, "health")
	return nil
}

func (f *fakeProbeAPI) RuntimeReadiness(context.Context, string) (runtimeReadiness, error) {
	f.calls = append(f.calls, "readiness")
	return runtimeReadiness{OK: true, Status: "ready"}, nil
}

func (f *fakeProbeAPI) CreateSession(_ context.Context, _, _ string, cast []castMemberInput, _ string) (streamSession, error) {
	f.calls = append(f.calls, "create")
	f.cast = cast
	f.status = "draft"
	return streamSession{ID: "session-1", Status: f.status}, nil
}

func (f *fakeProbeAPI) ListCast(context.Context, string, string) ([]castMember, error) {
	f.calls = append(f.calls, "cast")
	result := make([]castMember, len(f.cast))
	for index, item := range f.cast {
		result[index] = castMember{AIHostID: item.AIHostID, AIHostConfigID: item.AIHostConfigID, Role: item.Role, Position: item.Position}
	}
	return result, nil
}

func (f *fakeProbeAPI) StartRuntime(context.Context, string, string, bool, string) (runtimeStart, error) {
	f.calls = append(f.calls, "runtime-start")
	return runtimeStart{Session: &runtimeSession{Status: "active"}}, nil
}

func (f *fakeProbeAPI) PrepareSpeechCanary(context.Context, string, string) error {
	f.calls = append(f.calls, "speech-prepare")
	return nil
}

func (f *fakeProbeAPI) VerifyCommentSpeech(context.Context, string, string, string, time.Time, time.Duration) error {
	f.calls = append(f.calls, "comment-speech")
	return nil
}

func (f *fakeProbeAPI) MintMediaSources(context.Context, string, string) ([]mediaSource, error) {
	f.calls = append(f.calls, "media-sources")
	return append([]mediaSource(nil), f.sources...), nil
}

func (f *fakeProbeAPI) Say(context.Context, string, string, string) error {
	f.calls = append(f.calls, "say")
	return nil
}

func (f *fakeProbeAPI) StopRuntime(context.Context, string, string) error {
	f.calls = append(f.calls, "runtime-stop")
	return nil
}

func (f *fakeProbeAPI) Transition(_ context.Context, _, _, action, _ string) (streamSession, error) {
	f.calls = append(f.calls, action)
	statuses := map[string]string{"start": "preparing", "ready": "ready", "go-live": "live", "stop": "ending", "complete": "ended", "cancel": "canceled"}
	f.status = statuses[action]
	return streamSession{ID: "session-1", Status: f.status}, nil
}

func (f *fakeProbeAPI) StartEgress(context.Context, string, string, []string) (egressInfo, error) {
	f.calls = append(f.calls, "egress-start")
	return egressInfo{EgressID: "egress-1", Status: "EGRESS_STARTING", RecordingArtifactID: "artifact-1"}, nil
}

func (f *fakeProbeAPI) ListEgress(context.Context, string, string, bool) ([]egressInfo, error) {
	f.calls = append(f.calls, "egress-list")
	if f.egressStopped {
		return []egressInfo{{EgressID: "egress-1", Status: "EGRESS_COMPLETE", RecordingArtifactID: "artifact-1"}}, nil
	}
	return []egressInfo{{EgressID: "egress-1", Status: "EGRESS_ACTIVE", RecordingArtifactID: "artifact-1"}}, nil
}

func (f *fakeProbeAPI) StopEgress(context.Context, string, string, string) (egressInfo, error) {
	f.calls = append(f.calls, "egress-stop")
	f.egressStopped = true
	return egressInfo{EgressID: "egress-1", Status: "EGRESS_COMPLETE"}, nil
}

func (f *fakeProbeAPI) ListMedia(context.Context, string) ([]mediaArtifact, error) {
	f.calls = append(f.calls, "media-list")
	return []mediaArtifact{{ID: "artifact-1", Status: "ready", URL: "https://media.example/recording"}}, nil
}

type fakeMediaVerifier struct {
	err error
}

func (f fakeMediaVerifier) Verify(_ context.Context, sources []mediaSource, _ time.Duration) ([]mediaEvidence, error) {
	if f.err != nil {
		return nil, f.err
	}
	result := make([]mediaEvidence, len(sources))
	for index, source := range sources {
		result[index] = mediaEvidence{AIHostID: source.AIHostID, RemoteParticipants: 1, VideoRTPReceived: true}
	}
	return result, nil
}

func TestProbeRunnerSuccessAndCleanup(t *testing.T) {
	config := testProbeConfig()
	api := &fakeProbeAPI{sources: testMediaSources()}
	runner := newProbeRunner(api, fakeMediaVerifier{}, io.Discard)
	runner.interval = time.Millisecond
	runner.sleep = func(context.Context, time.Duration) error { return nil }
	runner.now = func() time.Time { return time.Unix(1_700_000_000, 0) }

	if err := runner.Run(context.Background(), config); err != nil {
		t.Fatalf("run: %v", err)
	}
	wantCanary := []string{"runtime-start", "speech-prepare", "media-sources", "say", "comment-speech"}
	if !containsCallSubsequence(api.calls, wantCanary) {
		t.Fatalf("calls = %#v, want canary subsequence %#v", api.calls, wantCanary)
	}
	wantTail := []string{"egress-stop", "egress-list", "media-list", "runtime-stop", "stop", "complete"}
	if len(api.calls) < len(wantTail) || !reflect.DeepEqual(api.calls[len(api.calls)-len(wantTail):], wantTail) {
		t.Fatalf("cleanup calls = %#v, want suffix %#v", api.calls, wantTail)
	}
}

func TestProbeRunnerCompensatesAfterMediaFailure(t *testing.T) {
	config := testProbeConfig()
	api := &fakeProbeAPI{sources: testMediaSources()}
	runner := newProbeRunner(api, fakeMediaVerifier{err: errors.New("no video packets")}, io.Discard)
	runner.sleep = func(context.Context, time.Duration) error { return nil }

	err := runner.Run(context.Background(), config)
	if err == nil {
		t.Fatal("expected media verification failure")
	}
	wantTail := []string{"runtime-stop", "cancel"}
	if len(api.calls) < len(wantTail) || !reflect.DeepEqual(api.calls[len(api.calls)-len(wantTail):], wantTail) {
		t.Fatalf("compensation calls = %#v, want suffix %#v", api.calls, wantTail)
	}
}

func testProbeConfig() probeConfig {
	return probeConfig{
		APIBaseURL:        "https://api.example.com/api/v1",
		AccessToken:       "token",
		TenantID:          "tenant-1",
		Cast:              []castMemberInput{{AIHostID: "host-1", AIHostConfigID: "config-1", Role: "primary", Position: 0}, {AIHostID: "host-2", AIHostConfigID: "config-2", Role: "cohost", Position: 1}},
		PlatformAccountID: "account-1",
		Execute:           true,
		MediaTimeout:      time.Second,
		EgressTimeout:     time.Second,
		RecordingTimeout:  time.Second,
		SpeechTimeout:     time.Second,
	}
}

func containsCallSubsequence(calls, expected []string) bool {
	position := 0
	for _, call := range calls {
		if position < len(expected) && call == expected[position] {
			position++
		}
	}
	return position == len(expected)
}

func testMediaSources() []mediaSource {
	return []mediaSource{
		{AIHostID: "host-1", Role: "primary", Position: 0, Primary: true, LiveKitURL: "wss://livekit.example", Token: "token-1"},
		{AIHostID: "host-2", Role: "cohost", Position: 1, LiveKitURL: "wss://livekit.example", Token: "token-2"},
	}
}
