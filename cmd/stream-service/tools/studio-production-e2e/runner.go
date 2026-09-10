package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

type probeRunner struct {
	api      liventoAPI
	media    mediaVerifier
	output   io.Writer
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
	interval time.Duration
}

type probeState struct {
	sessionID           string
	status              string
	runtimeStarted      bool
	egressID            string
	recordingArtifactID string
	closed              bool
}

func newProbeRunner(api liventoAPI, media mediaVerifier, output io.Writer) *probeRunner {
	return &probeRunner{
		api:      api,
		media:    media,
		output:   output,
		now:      time.Now,
		sleep:    sleepContext,
		interval: 2 * time.Second,
	}
}

func (r *probeRunner) Run(ctx context.Context, config probeConfig) (runErr error) {
	state := &probeState{}
	defer func() {
		if state.sessionID == "" || state.closed || config.KeepResources {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if cleanupErr := r.cleanup(cleanupCtx, config, state, false); cleanupErr != nil {
			runErr = errors.Join(runErr, fmt.Errorf("compensating cleanup failed: %w", cleanupErr))
		}
	}()

	r.pass("Gateway HTTPS health")
	if err := r.api.Health(ctx); err != nil {
		return err
	}
	readiness, err := r.api.RuntimeReadiness(ctx, config.TenantID)
	if err != nil {
		return fmt.Errorf("AI Runtime readiness failed: %w", err)
	}
	if !readiness.OK {
		return fmt.Errorf("AI Runtime is not ready (status=%s)", readiness.Status)
	}
	r.pass("AI Runtime provider readiness")

	runID := r.now().UTC().Format("20060102T150405.000000000")
	session, err := r.api.CreateSession(ctx, config.TenantID, config.PlatformAccountID, config.Cast, "studio-e2e-create-"+runID)
	if err != nil {
		return fmt.Errorf("create dedicated E2E session: %w", err)
	}
	state.sessionID = session.ID
	state.status = session.Status
	if state.sessionID == "" || state.status != "draft" {
		return fmt.Errorf("create session returned invalid id/status")
	}
	r.pass(fmt.Sprintf("Dedicated draft session created for %d KOL", len(config.Cast)))

	cast, err := r.api.ListCast(ctx, config.TenantID, state.sessionID)
	if err != nil {
		return fmt.Errorf("read canonical cast: %w", err)
	}
	if err := validateCanonicalCast(config.Cast, cast); err != nil {
		return err
	}
	r.pass("Canonical tenant-scoped cast persisted")

	start, err := r.api.StartRuntime(ctx, config.TenantID, state.sessionID, config.Sandbox, "studio-e2e-runtime-"+runID)
	if err != nil {
		return fmt.Errorf("start provider sessions: %w", err)
	}
	state.runtimeStarted = true
	if start.Session == nil || !isRuntimeActive(start.Session.Status) {
		return fmt.Errorf("AI Runtime start returned non-active status")
	}
	if err := r.api.PrepareSpeechCanary(ctx, config.TenantID, state.sessionID); err != nil {
		return fmt.Errorf("prepare Director speech canary: %w", err)
	}
	r.pass("Director catalog and run plan prepared with non-commercial canary data")
	sources, err := r.api.MintMediaSources(ctx, config.TenantID, state.sessionID)
	if err != nil {
		return fmt.Errorf("mint multi-KOL media sources: %w", err)
	}
	if err := validateMediaSources(config.Cast, sources); err != nil {
		return err
	}
	r.pass(fmt.Sprintf("Received %d short-lived, ordered media capabilities", len(sources)))

	evidence, err := r.media.Verify(ctx, sources, config.MediaTimeout)
	clearMediaCapabilities(sources)
	clearMediaCapabilities(start.MediaSources)
	if err != nil {
		return fmt.Errorf("LiveKit media verification failed: %w", err)
	}
	for _, item := range evidence {
		if !item.VideoRTPReceived {
			return fmt.Errorf("KOL %s did not produce video RTP", item.AIHostID)
		}
	}
	r.pass(fmt.Sprintf("Video RTP verified independently for all %d KOL rooms", len(evidence)))

	if err := r.transition(ctx, config, state, "start", "Production E2E bắt đầu chuẩn bị", "preparing"); err != nil {
		return err
	}
	if err := r.transition(ctx, config, state, "ready", "Production E2E xác nhận provider và media đã sẵn sàng", "ready"); err != nil {
		return err
	}

	egress, err := r.api.StartEgress(ctx, config.TenantID, state.sessionID, config.DestinationIDs)
	if err != nil {
		return fmt.Errorf("start managed Studio egress: %w", err)
	}
	state.egressID = egress.EgressID
	state.recordingArtifactID = egress.RecordingArtifactID
	if state.egressID == "" || state.recordingArtifactID == "" {
		return errors.New("egress did not return managed egress and recording artifact IDs")
	}
	_, err = r.waitForEgress(ctx, config, state.sessionID, state.egressID, true, len(config.DestinationIDs), config.EgressTimeout)
	if err != nil {
		return err
	}
	r.pass("Managed Studio Egress reached active state")

	if err := r.transition(ctx, config, state, "go-live", "Production E2E xác nhận egress hoạt động", "live"); err != nil {
		return err
	}
	if err := r.api.Say(ctx, config.TenantID, state.sessionID, "Livento đang kiểm tra tín hiệu phát trực tiếp an toàn."); err != nil {
		return fmt.Errorf("AI Runtime speech control failed: %w", err)
	}
	r.pass("AI Runtime speech control accepted")
	if err := r.api.VerifyCommentSpeech(
		ctx,
		config.TenantID,
		state.sessionID,
		"studio-e2e-comment-"+runID,
		r.now(),
		config.SpeechTimeout,
	); err != nil {
		return fmt.Errorf("AI Runtime comment-to-speech canary failed: %w", err)
	}
	r.pass("Viewer comment completed a Director answer-to-speech turn")
	if config.HoldDuration > 0 {
		if err := r.sleep(ctx, config.HoldDuration); err != nil {
			return err
		}
	}

	if config.KeepResources {
		r.pass("Resources intentionally kept active by operator request")
		state.closed = true
		return nil
	}
	if err := r.cleanup(ctx, config, state, true); err != nil {
		return err
	}
	state.closed = true
	r.pass("Egress, recording, AI Runtime and stream lifecycle cleaned up")
	return nil
}

func (r *probeRunner) cleanup(ctx context.Context, config probeConfig, state *probeState, verifyRecording bool) error {
	var combined error
	if state.egressID != "" {
		if _, err := r.api.StopEgress(ctx, config.TenantID, state.sessionID, state.egressID); err != nil {
			combined = errors.Join(combined, fmt.Errorf("stop egress: %w", err))
		} else {
			if _, err := r.waitForEgress(ctx, config, state.sessionID, state.egressID, false, 0, config.EgressTimeout); err != nil {
				combined = errors.Join(combined, err)
			}
			if verifyRecording && state.recordingArtifactID != "" {
				if err := r.waitForRecording(ctx, config, state.recordingArtifactID); err != nil {
					combined = errors.Join(combined, err)
				} else {
					r.pass("Managed recording is ready in the Studio library")
				}
			}
			state.egressID = ""
		}
	}
	if state.runtimeStarted {
		if err := r.api.StopRuntime(ctx, config.TenantID, state.sessionID); err != nil {
			combined = errors.Join(combined, fmt.Errorf("stop AI Runtime: %w", err))
		} else {
			state.runtimeStarted = false
		}
	}
	switch state.status {
	case "draft", "scheduled", "preparing", "ready":
		session, err := r.api.Transition(ctx, config.TenantID, state.sessionID, "cancel", "Production E2E cleanup")
		if err != nil {
			combined = errors.Join(combined, fmt.Errorf("cancel E2E session: %w", err))
		} else {
			state.status = session.Status
		}
	case "live", "paused":
		session, err := r.api.Transition(ctx, config.TenantID, state.sessionID, "stop", "Production E2E cleanup")
		if err != nil {
			combined = errors.Join(combined, fmt.Errorf("request E2E session stop: %w", err))
		} else {
			state.status = session.Status
		}
		if state.status == "ending" {
			session, err = r.api.Transition(ctx, config.TenantID, state.sessionID, "complete", "Production E2E cleanup complete")
			if err != nil {
				combined = errors.Join(combined, fmt.Errorf("complete E2E session: %w", err))
			} else {
				state.status = session.Status
			}
		}
	case "ending":
		session, err := r.api.Transition(ctx, config.TenantID, state.sessionID, "complete", "Production E2E cleanup complete")
		if err != nil {
			combined = errors.Join(combined, fmt.Errorf("complete E2E session: %w", err))
		} else {
			state.status = session.Status
		}
	}
	return combined
}

func (r *probeRunner) transition(ctx context.Context, config probeConfig, state *probeState, action, reason, expected string) error {
	session, err := r.api.Transition(ctx, config.TenantID, state.sessionID, action, reason)
	if err != nil {
		return fmt.Errorf("transition %s: %w", action, err)
	}
	state.status = session.Status
	if state.status != expected {
		return fmt.Errorf("transition %s returned status %s, expected %s", action, state.status, expected)
	}
	r.pass("Stream lifecycle reached " + expected)
	return nil
}

func (r *probeRunner) waitForEgress(ctx context.Context, config probeConfig, sessionID, egressID string, active bool, expectedStreams int, timeout time.Duration) (egressInfo, error) {
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		items, err := r.api.ListEgress(waitCtx, config.TenantID, sessionID, false)
		if err != nil {
			return egressInfo{}, fmt.Errorf("list egress: %w", err)
		}
		for _, item := range items {
			if item.EgressID != egressID {
				continue
			}
			status := strings.ToUpper(item.Status)
			if isEgressFailure(status) {
				return egressInfo{}, fmt.Errorf("egress entered terminal failure status %s", status)
			}
			if active && status == "EGRESS_ACTIVE" {
				for _, stream := range item.StreamResults {
					streamStatus := strings.ToUpper(strings.TrimSpace(stream.Status))
					if streamStatus == "FAILED" || strings.TrimSpace(stream.Error) != "" {
						return egressInfo{}, errors.New("one or more backend-managed stream outputs failed")
					}
				}
				if len(item.StreamResults) >= expectedStreams {
					return item, nil
				}
			}
			if !active && isEgressComplete(status) {
				return item, nil
			}
		}
		if err := r.sleep(waitCtx, r.interval); err != nil {
			return egressInfo{}, fmt.Errorf("timed out waiting for egress active=%t", active)
		}
	}
}

func (r *probeRunner) waitForRecording(ctx context.Context, config probeConfig, artifactID string) error {
	waitCtx, cancel := context.WithTimeout(ctx, config.RecordingTimeout)
	defer cancel()
	for {
		items, err := r.api.ListMedia(waitCtx, config.TenantID)
		if err != nil {
			return fmt.Errorf("list Studio media: %w", err)
		}
		for _, item := range items {
			if item.ID == artifactID && item.Status == "ready" && strings.TrimSpace(item.URL) != "" {
				return nil
			}
		}
		if err := r.sleep(waitCtx, r.interval); err != nil {
			return errors.New("managed recording did not become ready before timeout")
		}
	}
}

func validateCanonicalCast(expected []castMemberInput, actual []castMember) error {
	if len(actual) != len(expected) {
		return fmt.Errorf("canonical cast has %d members, expected %d", len(actual), len(expected))
	}
	for index := range expected {
		if actual[index].AIHostID != expected[index].AIHostID || actual[index].AIHostConfigID != expected[index].AIHostConfigID || actual[index].Position != index || actual[index].Role != expected[index].Role {
			return fmt.Errorf("canonical cast member %d does not match the requested ordered binding", index+1)
		}
	}
	return nil
}

func validateMediaSources(cast []castMemberInput, sources []mediaSource) error {
	if len(sources) != len(cast) {
		return fmt.Errorf("media source count is %d, expected %d", len(sources), len(cast))
	}
	seen := make(map[string]struct{}, len(sources))
	primaryCount := 0
	positions := make([]int, 0, len(sources))
	for index, source := range sources {
		if source.AIHostID != cast[index].AIHostID || source.Position != index || source.Role != cast[index].Role {
			return fmt.Errorf("media source %d is not aligned with the canonical cast", index+1)
		}
		if strings.TrimSpace(source.LiveKitURL) == "" || strings.TrimSpace(source.Token) == "" {
			return fmt.Errorf("media source %d is incomplete", index+1)
		}
		if _, exists := seen[source.AIHostID]; exists {
			return fmt.Errorf("media source host %q is duplicated", source.AIHostID)
		}
		seen[source.AIHostID] = struct{}{}
		positions = append(positions, source.Position)
		if source.Primary {
			primaryCount++
		}
	}
	sort.Ints(positions)
	if primaryCount != 1 || len(positions) == 0 || positions[0] != 0 || positions[len(positions)-1] != len(positions)-1 {
		return errors.New("media sources must contain one primary and contiguous positions")
	}
	return nil
}

func clearMediaCapabilities(sources []mediaSource) {
	for index := range sources {
		sources[index].Token = ""
		sources[index].LiveKitURL = ""
	}
}

func isRuntimeActive(status string) bool {
	status = strings.ToLower(strings.TrimSpace(status))
	return status == "active" || status == "running" || status == "started"
}

func isEgressFailure(status string) bool {
	return status == "EGRESS_FAILED" || status == "EGRESS_ABORTED" || status == "EGRESS_LIMIT_REACHED"
}

func isEgressComplete(status string) bool {
	return status == "EGRESS_COMPLETE"
}

func (r *probeRunner) pass(message string) {
	_, _ = fmt.Fprintf(r.output, "[PASS] %s\n", message)
}

func sleepContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
