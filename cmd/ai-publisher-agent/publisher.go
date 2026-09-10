package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/livekit/protocol/livekit"
	"github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/oggreader"
)

type SessionPublisher struct {
	SessionID  string
	Room       *lksdk.Room
	AudioTrack *lksdk.LocalSampleTrack
	Logger     *slog.Logger
	cancelCtx  context.CancelFunc
	ctx        context.Context
}

func NewSessionPublisher(ctx context.Context, sessionID, roomName, host, apiKey, apiSecret string, connectTimeout time.Duration, logger *slog.Logger) (*SessionPublisher, error) {
	pCtx, cancel := context.WithCancel(ctx)
	if connectTimeout <= 0 {
		connectTimeout = 15 * time.Second
	}
	connectCtx, cancelConnect := context.WithTimeout(pCtx, connectTimeout)
	defer cancelConnect()

	// Connect to Room
	room := lksdk.NewRoom(&lksdk.RoomCallback{})
	err := room.JoinWithContext(connectCtx, host, lksdk.ConnectInfo{
		APIKey:              apiKey,
		APISecret:           apiSecret,
		RoomName:            roomName,
		ParticipantIdentity: "ai-host-" + sessionID,
		ParticipantName:     "AI Host",
	}, lksdk.WithConnectTimeout(connectTimeout), lksdk.WithAutoSubscribe(false))

	if err != nil {
		room.Disconnect()
		cancel()
		return nil, fmt.Errorf("failed to connect to room: %w", err)
	}

	// Create Audio Track
	track, err := lksdk.NewLocalSampleTrack(webrtc.RTPCodecCapability{
		MimeType:  webrtc.MimeTypeOpus,
		ClockRate: 48000,
		Channels:  2,
	})
	if err != nil {
		room.Disconnect()
		cancel()
		return nil, fmt.Errorf("failed to create audio track: %w", err)
	}

	// Publish Track
	_, err = room.LocalParticipant.PublishTrack(track, &lksdk.TrackPublicationOptions{
		Name:   "ai-audio",
		Source: livekit.TrackSource_MICROPHONE,
	})
	if err != nil {
		room.Disconnect()
		cancel()
		return nil, fmt.Errorf("failed to publish track: %w", err)
	}

	logger.Info("Joined room and published audio track", "room", roomName, "session", sessionID)

	return &SessionPublisher{
		SessionID:  sessionID,
		Room:       room,
		AudioTrack: track,
		Logger:     logger,
		cancelCtx:  cancel,
		ctx:        pCtx,
	}, nil
}

func (p *SessionPublisher) Close() {
	p.cancelCtx()
	if p.Room != nil {
		p.Room.Disconnect()
	}
}

// PlayOggFile reads an Ogg file and streams its packets to the LocalSampleTrack
func (p *SessionPublisher) PlayOggFile(filePath string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("failed to open ogg file: %w", err)
	}
	defer file.Close()

	// Open on oggfile
	ogg, _, err := oggreader.NewWith(file)
	if err != nil {
		return fmt.Errorf("failed to read ogg file: %w", err)
	}

	// Keep track of last granule, the difference is the amount of samples in the buffer
	var lastGranule uint64

	for {
		if p.ctx.Err() != nil {
			return p.ctx.Err()
		}

		pageData, pageHeader, oggErr := ogg.ParseNextPage()
		if errors.Is(oggErr, io.EOF) {
			break
		}
		if oggErr != nil {
			return fmt.Errorf("failed to parse ogg page: %w", oggErr)
		}

		// The amount of samples is the difference between the last and current granule
		sampleCount := float64(pageHeader.GranulePosition - lastGranule)
		lastGranule = pageHeader.GranulePosition
		sampleDuration := time.Duration((sampleCount/48000)*1000) * time.Millisecond

		if err := p.AudioTrack.WriteSample(media.Sample{Data: pageData, Duration: sampleDuration}, nil); err != nil {
			return fmt.Errorf("failed to write sample: %w", err)
		}

		time.Sleep(sampleDuration)
	}

	return nil
}
