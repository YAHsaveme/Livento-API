package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4"
)

type mediaEvidence struct {
	AIHostID           string
	RemoteParticipants int
	VideoRTPReceived   bool
}

type mediaVerifier interface {
	Verify(context.Context, []mediaSource, time.Duration) ([]mediaEvidence, error)
}

type liveKitMediaVerifier struct {
	allowInsecureLocal bool
}

func (v liveKitMediaVerifier) Verify(ctx context.Context, sources []mediaSource, timeout time.Duration) ([]mediaEvidence, error) {
	if len(sources) == 0 {
		return nil, errors.New("no LiveKit media sources were returned")
	}
	type result struct {
		index    int
		evidence mediaEvidence
		err      error
	}
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan result, len(sources))
	for index, source := range sources {
		go func(index int, source mediaSource) {
			evidence, err := v.verifySource(probeCtx, source, timeout)
			results <- result{index: index, evidence: evidence, err: err}
		}(index, source)
	}
	evidence := make([]mediaEvidence, len(sources))
	var combined error
	for range sources {
		item := <-results
		evidence[item.index] = item.evidence
		if item.err != nil {
			combined = errors.Join(combined, item.err)
			cancel()
		}
	}
	return evidence, combined
}

func (v liveKitMediaVerifier) verifySource(ctx context.Context, source mediaSource, timeout time.Duration) (mediaEvidence, error) {
	evidence := mediaEvidence{AIHostID: source.AIHostID}
	if strings.TrimSpace(source.Token) == "" || strings.TrimSpace(source.LiveKitURL) == "" {
		return evidence, fmt.Errorf("KOL position %d returned an incomplete media capability", source.Position)
	}
	parsed, err := url.Parse(source.LiveKitURL)
	if err != nil || parsed.Host == "" {
		return evidence, fmt.Errorf("KOL position %d returned an invalid LiveKit URL", source.Position)
	}
	local := parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "::1"
	if parsed.Scheme != "wss" && !(local && v.allowInsecureLocal && parsed.Scheme == "ws") {
		return evidence, fmt.Errorf("KOL position %d LiveKit URL must use WSS", source.Position)
	}

	videoPacket := make(chan struct{}, 1)
	callbacks := lksdk.NewRoomCallback()
	callbacks.OnTrackSubscribed = func(track *webrtc.TrackRemote, _ *lksdk.RemoteTrackPublication, _ *lksdk.RemoteParticipant) {
		if track.Kind() != webrtc.RTPCodecTypeVideo {
			return
		}
		go func() {
			if _, _, readErr := track.ReadRTP(); readErr == nil {
				select {
				case videoPacket <- struct{}{}:
				default:
				}
			}
		}()
	}
	room := lksdk.NewRoom(callbacks)
	defer room.Disconnect()
	connectCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := room.JoinWithContextAndToken(connectCtx, source.LiveKitURL, source.Token, lksdk.WithAutoSubscribe(true), lksdk.WithConnectTimeout(timeout)); err != nil {
		return evidence, fmt.Errorf("KOL position %d could not join LiveKit because the capability, network or room was rejected", source.Position)
	}
	evidence.RemoteParticipants = len(room.GetRemoteParticipants())
	select {
	case <-connectCtx.Done():
		return evidence, fmt.Errorf("KOL position %d produced no video RTP before timeout", source.Position)
	case <-videoPacket:
		evidence.VideoRTPReceived = true
		return evidence, nil
	}
}
