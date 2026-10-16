package main

import (
	"log/slog"
	"os"
	"strings"

	"github.com/livento/livento/cmd/stream-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/livekit"
)

// P0-FB-010 wiring. Everything here is inert unless P0_MEDIA_JOIN_ENABLED=true;
// the P0 egress hardening (server-orchestrated only, binding destination only)
// is always on for Facebook P0 sessions.

func p0EgressProfile() usecase.P0EgressProfile {
	return usecase.P0EgressProfile{
		KeyFrameIntervalSec: float64(config.GetEnvInt("P0_EGRESS_KEYFRAME_INTERVAL_SEC", 2)),
		AudioCodec:          config.GetEnv("P0_EGRESS_AUDIO_CODEC", "AAC"),
		CanvasOverride:      strings.ToLower(strings.TrimSpace(config.GetEnv("P0_EGRESS_CANVAS", ""))),
	}
}

func p0MediaJoinConfig(liveKitHost string) usecase.P0MediaJoinConfig {
	return usecase.P0MediaJoinConfig{
		Enabled:              config.GetEnvBool("P0_MEDIA_JOIN_ENABLED", false),
		LiveKitHost:          liveKitHost,
		AvatarIdentity:       config.GetEnv("P0_MEDIA_AVATAR_IDENTITY", "lemonslice-avatar-agent"),
		RuntimeAudioIdentity: config.GetEnv("P0_MEDIA_RUNTIME_AUDIO_IDENTITY", ""),
		AudioFallback:        config.GetEnvBool("AVATAR_AUDIO_FALLBACK_PUBLISH", false),
		AcceptedIngestHealth: splitList(config.GetEnv("P0_MEDIA_ACCEPTED_INGEST_HEALTH", "")),
		AvatarWaitBound:      config.GetEnvDuration("P0_MEDIA_AVATAR_WAIT_BOUND", 0),
		EgressActiveBound:    config.GetEnvDuration("P0_MEDIA_EGRESS_ACTIVE_BOUND", 0),
		OpeningPlaybackBound: config.GetEnvDuration("P0_MEDIA_OPENING_PLAYBACK_BOUND", 0),
		Interval:             config.GetEnvDuration("P0_MEDIA_JOIN_INTERVAL", 0),
		LiveGoneDetection:    config.GetEnvBool("LIVENTO_FAILURE_SUPERVISOR_ENABLED", false),
		WarmIngestEvidence:   true,
	}
}

func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// buildP0MediaJoin returns nil when the media join is disabled. When it is
// enabled but a dependency is missing the service refuses to start: a half
// configured gate must never fail open.
func buildP0MediaJoin(logger *slog.Logger, cfg usecase.P0MediaJoinConfig, deps usecase.P0MediaJoinDeps, lkClient *livekit.Client) *usecase.P0MediaJoin {
	if !cfg.Enabled {
		return nil
	}
	if lkClient == nil || deps.Platform == nil || deps.Runtime == nil {
		logger.Error("P0_MEDIA_JOIN_ENABLED requires LiveKit, PLATFORM_CONNECTOR_INTERNAL_SECRET and AI_CONNECTOR_INTERNAL_SECRET")
		os.Exit(1)
	}
	deps.LiveKit, deps.Logger = lkClient, logger
	return usecase.NewP0MediaJoin(cfg, deps)
}
